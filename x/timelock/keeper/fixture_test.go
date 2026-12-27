package keeper

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	storetypes "cosmossdk.io/store/types"
	upgradekeeper "cosmossdk.io/x/upgrade/keeper"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/codec"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectestutil "github.com/cosmos/cosmos-sdk/codec/testutil"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/timelock/types"
)

func init() {
	sdk.GetConfig().SetBech32PrefixForAccount("trueopen", "trueopenpub")
}

const hour = uint64(3600)

var (
	govAddress  = authtypes.NewModuleAddress(types.GovModuleName)
	brake       = sdk.AccAddress("canceller-address-20")
	somebody    = sdk.AccAddress("some-other-address20")
	genesisTime = time.Unix(1_800_000_000, 0).UTC()
)

// errStoreFault is how the store reports a failed read.
var errStoreFault = errors.New("read failed")

// effects is the message server the queued messages reach. It records what ran
// in a store of its own, and the coin denom selects how the message behaves.
type effects struct {
	banktypes.UnimplementedMsgServer
	key      storetypes.StoreKey
	upgrades *upgradekeeper.Keeper
}

func (e *effects) Send(ctx context.Context, msg *banktypes.MsgSend) (*banktypes.MsgSendResponse, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	store := sdkCtx.KVStore(e.key)
	count := uint64(0)
	if bz := store.Get([]byte("count")); bz != nil {
		count = binary.BigEndian.Uint64(bz)
	}
	coin := msg.Amount[0]
	store.Set(binary.BigEndian.AppendUint64([]byte("run"), count), binary.BigEndian.AppendUint64(nil, coin.Amount.Uint64()))
	store.Set([]byte("count"), binary.BigEndian.AppendUint64(nil, count+1))
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent("effect"))
	switch coin.Denom {
	case "fail":
		return nil, errors.New("refused by the handler")
	case "panic":
		panic("the handler gave up on " + coin.String())
	case "gas":
		for {
			sdkCtx.GasMeter().ConsumeGas(1_000_000, "loop")
		}
	}
	return &banktypes.MsgSendResponse{}, nil
}

// SoftwareUpgrade records the height of the plan as its effect, and writes the plan.
func (e *effects) SoftwareUpgrade(ctx context.Context, msg *upgradetypes.MsgSoftwareUpgrade) (*upgradetypes.MsgSoftwareUpgradeResponse, error) {
	_, err := e.Send(ctx, &banktypes.MsgSend{Amount: sdk.Coins{sdk.NewInt64Coin("plan", msg.Plan.Height)}})
	if err == nil {
		err = e.upgrades.ScheduleUpgrade(ctx, msg.Plan)
	}
	return &upgradetypes.MsgSoftwareUpgradeResponse{}, err
}

func (e *effects) CancelUpgrade(ctx context.Context, _ *upgradetypes.MsgCancelUpgrade) (*upgradetypes.MsgCancelUpgradeResponse, error) {
	return &upgradetypes.MsgCancelUpgradeResponse{}, e.upgrades.ClearUpgradePlan(ctx)
}

type fixture struct {
	t        *testing.T
	k        Keeper
	ctx      sdk.Context
	server   types.MsgServer
	query    types.QueryServer
	registry codectypes.InterfaceRegistry
	cdc      codec.Codec
	storeKey storetypes.StoreKey
	effects  storetypes.StoreKey
	upgrades *upgradekeeper.Keeper
	lane     *laneHost
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	genesis := types.DefaultGenesis()
	genesis.Params.CancellerAddress = brake.String()
	return newFixtureFrom(t, *genesis)
}

func newFixtureFrom(t *testing.T, genesis types.GenesisState) *fixture {
	t.Helper()
	return newFixtureOn(t, "trueopen-localnet-1", genesis)
}

func newFixtureOn(t *testing.T, chainID string, genesis types.GenesisState) *fixture {
	t.Helper()
	keys := storetypes.NewKVStoreKeys(types.StoreKey, "effects", upgradetypes.StoreKey)
	ctx := testutil.DefaultContextWithKeys(keys, nil, nil).WithChainID(chainID).WithBlockHeight(10).WithBlockTime(genesisTime)
	registry := codectestutil.CodecOptions{AccAddressPrefix: "trueopen", ValAddressPrefix: "trueopenvaloper"}.NewInterfaceRegistry()
	types.RegisterInterfaces(registry)
	banktypes.RegisterInterfaces(registry)
	upgradetypes.RegisterInterfaces(registry)
	govv1.RegisterInterfaces(registry)
	govv1beta1.RegisterInterfaces(registry)
	cdc := codec.NewProtoCodec(registry)
	router := baseapp.NewMsgServiceRouter()
	router.SetInterfaceRegistry(registry)
	k := NewKeeper(runtime.NewKVStoreService(keys[types.StoreKey]), cdc, addresscodec.NewBech32Codec("trueopen"), govAddress, router)
	k.SetCancellerCheck(func(context.Context, string) error { return nil })
	upgrades := upgradekeeper.NewKeeper(nil, runtime.NewKVStoreService(keys[upgradetypes.StoreKey]), cdc, t.TempDir(), nil, govAddress.String())
	lane := &laneHost{}
	k.SetEmergencyDeps(EmergencyDeps{Upgrades: upgrades, Seats: lane, Validators: lane})
	server := NewMsgServerImpl(k)
	types.RegisterMsgServer(router, server)
	banktypes.RegisterMsgServer(router, &effects{key: keys["effects"], upgrades: upgrades})
	upgradetypes.RegisterMsgServer(router, &effects{key: keys["effects"], upgrades: upgrades})
	require.NoError(t, k.InitGenesis(ctx, genesis))
	return &fixture{
		t: t, k: k, ctx: ctx, server: server, query: NewQueryServerImpl(k), registry: registry, cdc: cdc,
		storeKey: keys[types.StoreKey], effects: keys["effects"], upgrades: upgrades, lane: lane,
	}
}

// spend is a governance message whose effect is the given number.
func spend(denom string, number int64) sdk.Msg {
	return banktypes.NewMsgSend(govAddress, somebody, sdk.Coins{sdk.NewInt64Coin(denom, number)})
}

func pack(t *testing.T, messages ...sdk.Msg) []*codectypes.Any {
	t.Helper()
	packed := make([]*codectypes.Any, len(messages))
	for i, message := range messages {
		var err error
		packed[i], err = codectypes.NewAnyWithValue(message)
		require.NoError(t, err)
	}
	return packed
}

func (f *fixture) tryQueue(messages ...sdk.Msg) (*types.MsgQueueTimelockedResponse, error) {
	return f.server.QueueTimelocked(f.ctx, &types.MsgQueueTimelocked{Authority: govAddress.String(), Messages: pack(f.t, messages...)})
}

func (f *fixture) queue(messages ...sdk.Msg) uint64 {
	f.t.Helper()
	response, err := f.tryQueue(messages...)
	require.NoError(f.t, err)
	return response.OperationId
}

func (f *fixture) cancel(signer sdk.AccAddress, id uint64) error {
	_, err := f.server.CancelTimelocked(f.ctx, &types.MsgCancelTimelocked{CancellerAddress: signer.String(), OperationId: id, Reason: "wrong recipient"})
	return err
}

// block moves the clock and runs the end of the next block.
func (f *fixture) block(seconds uint64) {
	f.t.Helper()
	f.ctx = f.ctx.WithBlockHeight(f.ctx.BlockHeight() + 1).
		WithBlockTime(f.ctx.BlockTime().Add(time.Duration(seconds) * time.Second)).
		WithEventManager(sdk.NewEventManager())
	require.NoError(f.t, f.k.EndBlocker(f.ctx))
}

func (f *fixture) operation(id uint64) types.QueuedOperation {
	f.t.Helper()
	operation, err := f.k.Operations.Get(f.ctx, id)
	require.NoError(f.t, err)
	return operation
}

func (f *fixture) status(id uint64) types.OperationStatus { return f.operation(id).Status }

// ran lists the effects in the order they were applied.
func (f *fixture) ran() []uint64 {
	numbers := []uint64{}
	iterator := storetypes.KVStorePrefixIterator(f.ctx.KVStore(f.effects), []byte("run"))
	defer func() { require.NoError(f.t, iterator.Close()) }()
	for ; iterator.Valid(); iterator.Next() {
		numbers = append(numbers, binary.BigEndian.Uint64(iterator.Value()))
	}
	return numbers
}

func (f *fixture) queueKeys() []queueKey {
	f.t.Helper()
	iterator, err := f.k.Queue.Iterate(f.ctx, nil)
	require.NoError(f.t, err)
	keys, err := iterator.Keys()
	require.NoError(f.t, err)
	return keys
}

func (f *fixture) params() types.TimelockParamsV1 {
	f.t.Helper()
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(f.t, err)
	return params
}

// name lets governance name a canceller.
func (f *fixture) name(address string) error {
	_, err := f.server.UpdateTimelockParams(f.ctx, f.paramsUpdate(func(p *types.TimelockParamsV1) { p.CancellerAddress = address }))
	return err
}

func (f *fixture) accept(signer sdk.AccAddress) error {
	_, err := f.server.AcceptTimelockCanceller(f.ctx, &types.MsgAcceptTimelockCanceller{CancellerAddress: signer.String()})
	return err
}

// paramsUpdate is an update against the version in force.
func (f *fixture) paramsUpdate(change func(*types.TimelockParamsV1)) *types.MsgUpdateTimelockParams {
	f.t.Helper()
	meta, err := f.k.ParamsMeta.Get(f.ctx)
	require.NoError(f.t, err)
	params := f.params()
	change(&params)
	return &types.MsgUpdateTimelockParams{ExpectedVersion: meta.ParamsVersion, Params: params, Authority: govAddress.String()}
}

func (f *fixture) eventTypes() []string {
	names := []string{}
	for _, event := range f.ctx.EventManager().Events() {
		names = append(names, event.Type)
	}
	return names
}

const (
	queued    = types.OperationStatus_OPERATION_STATUS_QUEUED
	executed  = types.OperationStatus_OPERATION_STATUS_EXECUTED
	failed    = types.OperationStatus_OPERATION_STATUS_FAILED
	cancelled = types.OperationStatus_OPERATION_STATUS_CANCELLED
)
