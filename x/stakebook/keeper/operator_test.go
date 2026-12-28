package keeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/log"
	sdkmath "cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/codec"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// The application passes this one to SetOperatorLinks.
var _ types.ConsensusValidators = (*stakingkeeper.Keeper)(nil)

const (
	opGateway   = types.StakeRole_STAKE_ROLE_GATEWAY
	opValidator = types.StakeRole_STAKE_ROLE_VALIDATOR

	opStartDay  = uint64(20_000)
	opThreshold = uint64(30_000_000_000_000)
	opPurse     = uint64(1_000_000_000_000_000)
)

// operatorHost is the bank, the hub and x/staking of these tests.
type operatorHost struct {
	enabled    bool
	money      map[string]uint64
	fund       uint64
	openOrders map[string]uint64 // when the open order was accepted
	validators map[string]stakingtypes.Validator
	bonded     []string
	oldest     uint64
}

func (h *operatorHost) GetModuleAddress(name string) sdk.AccAddress { return address.Module(name)[:20] }
func (h *operatorHost) GetHubParams(sdk.Context) hubtypes.HubParamsSnapshot {
	return hubtypes.HubParamsSnapshot{NativeTokenEnabled: h.enabled}
}
func (h *operatorHost) move(from, to string, coins sdk.Coins) error {
	amount := coins.AmountOf(shared.NativeDenom).Uint64()
	if h.money[from] < amount {
		return errors.New("insufficient funds")
	}
	h.money[from] -= amount
	h.money[to] += amount
	return nil
}
func (h *operatorHost) SendCoinsFromAccountToModule(_ context.Context, from sdk.AccAddress, to string, coins sdk.Coins) error {
	return h.move(from.String(), to, coins)
}
func (h *operatorHost) SendCoinsFromModuleToAccount(_ context.Context, from string, to sdk.AccAddress, coins sdk.Coins) error {
	return h.move(from, to.String(), coins)
}
func (h *operatorHost) SendCoinsFromModuleToModule(_ context.Context, from, to string, coins sdk.Coins) error {
	return h.move(from, to, coins)
}
func (h *operatorHost) GetBalance(_ context.Context, addr sdk.AccAddress, denom string) sdk.Coin {
	return sdk.NewCoin(denom, sdkmath.NewIntFromUint64(h.money[addr.String()]))
}
func (h *operatorHost) CreditSecurityFund(_ context.Context, amount uint64) error {
	h.fund += amount
	return nil
}
func (h *operatorHost) HasOpenGatewayOrders(_ context.Context, gateway sdk.AccAddress, before uint64) (bool, error) {
	accepted, open := h.openOrders[gateway.String()]
	return open && accepted < before, nil
}
func (h *operatorHost) GetValidator(_ context.Context, addr sdk.ValAddress) (stakingtypes.Validator, error) {
	if validator, ok := h.validators[sdk.AccAddress(addr).String()]; ok {
		return validator, nil
	}
	return stakingtypes.Validator{}, stakingtypes.ErrNoValidatorFound
}
func (h *operatorHost) GetValidatorByConsAddr(ctx context.Context, cons sdk.ConsAddress) (stakingtypes.Validator, error) {
	return h.GetValidator(ctx, sdk.ValAddress(cons))
}
func (h *operatorHost) GetBondedValidatorsByPower(context.Context) (list []stakingtypes.Validator, err error) {
	for _, name := range h.bonded {
		list = append(list, h.validators[name])
	}
	return list, nil
}
func (h *operatorHost) IsGateway(context.Context, sdk.AccAddress) (bool, error) { return true, nil }
func (h *operatorHost) IsGPUNode(context.Context, sdk.AccAddress) (bool, error) { return true, nil }
func (h *operatorHost) OldestClaimableDay(context.Context) (uint64, error)      { return h.oldest, nil }

// strictLogger fails the test on an error line: block steps only log failures.
type strictLogger struct {
	log.Logger
	t *testing.T
}

func (l strictLogger) Error(msg string, args ...any) { l.t.Errorf("%s %v", msg, args) }

type operatorFixture struct {
	*testing.T
	k    Keeper
	ctx  sdk.Context
	key  *storetypes.KVStoreKey
	host *operatorHost
	msg  *msgServer
	q    *queryServer
}

func newOperatorKeeper(t *testing.T, host *operatorHost) (Keeper, sdk.Context, *storetypes.KVStoreKey) {
	key := storetypes.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContextWithDB(t, key, storetypes.NewTransientStoreKey("t")).Ctx
	k, ctx := operatorKeeperOn(t, host, ctx, key)
	return k, ctx, key
}

func operatorKeeperOn(t *testing.T, host *operatorHost, ctx sdk.Context, key *storetypes.KVStoreKey) (Keeper, sdk.Context) {
	cdc := codec.NewProtoCodec(codectypes.NewInterfaceRegistry())
	k := NewKeeper(runtime.NewKVStoreService(key), cdc, addresscodec.NewBech32Codec(sdk.GetConfig().GetBech32AccountAddrPrefix()),
		address.Module("gov")[:20], host, host, host)
	k.SetOperatorLinks(host, host)
	return k, ctx.WithLogger(strictLogger{log.NewNopLogger(), t}).WithBlockTime(time.Unix(int64(opStartDay*operatorDaySeconds+3_600), 0).UTC())
}

func newOperatorHost() *operatorHost {
	return &operatorHost{
		enabled: true, money: map[string]uint64{}, openOrders: map[string]uint64{},
		validators: map[string]stakingtypes.Validator{},
	}
}

func newOperatorFixture(t *testing.T) *operatorFixture {
	host := newOperatorHost()
	k, ctx, key := newOperatorKeeper(t, host)
	return operatorFixtureOn(t, host, k, ctx, key)
}

func operatorFixtureOn(t *testing.T, host *operatorHost, k Keeper, ctx sdk.Context, key *storetypes.KVStoreKey) *operatorFixture {
	require.NoError(t, k.InitGenesis(ctx, *types.DefaultGenesis()))
	return &operatorFixture{T: t, k: k, ctx: ctx, key: key, host: host, msg: &msgServer{k: k}, q: &queryServer{k: k}}
}

func opAddr(n int) sdk.AccAddress { return address.Module("operator test", []byte{byte(n)})[:20] }

func (f *operatorFixture) user(n int) string {
	name := opAddr(n).String()
	if _, ok := f.host.money[name]; !ok {
		f.host.money[name] = opPurse
	}
	return name
}

// validator registers a consensus validator and gives it own stake.
func (f *operatorFixture) validator(n int, self uint64) string {
	name := f.user(n)
	f.host.validators[name] = stakingtypes.Validator{
		OperatorAddress: sdk.ValAddress(opAddr(n)).String(), DelegatorShares: sdkmath.LegacyOneDec(), Status: stakingtypes.Bonded,
	}
	f.host.bonded = append(f.host.bonded, name)
	if self > 0 {
		f.deposit(n, opValidator, self)
	}
	return name
}

func (f *operatorFixture) deposit(n int, role types.StakeRole, amount uint64) {
	f.user(n)
	_, err := f.k.depositOperatorStake(f.ctx, opAddr(n), role, amount)
	require.NoError(f, err)
}

// lend gives a validator bootstrap funds from a pool that is filled for it.
func (f *operatorFixture) lend(n int, amount uint64) { f.lendAs(opValidator, n, amount) }

func (f *operatorFixture) lendAs(role types.StakeRole, n int, amount uint64) {
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(f, err)
	params.BootstrapOperatorAddress = opAddr(250).String()
	require.NoError(f, f.k.Params.Set(f.ctx, params))
	pool, err := f.k.BootstrapPool.Get(f.ctx)
	require.NoError(f, err)
	available, err := shared.ParseAmount(pool.Available)
	require.NoError(f, err)
	pool.Available = shared.NewAmount(available + amount)
	require.NoError(f, f.k.BootstrapPool.Set(f.ctx, pool))
	f.host.money[f.host.GetModuleAddress(types.BootstrapPoolModuleName).String()] += amount
	require.NoError(f, f.k.AllocateBootstrapFor(f.ctx, opAddr(250), opAddr(n), uint32(role), amount, f.today()+30, 0))
}

// recorded is the newest voting power row of one source.
func (f *operatorFixture) recorded(n int, source types.VotingPowerSource) (uint64, string) {
	row, found, err := f.k.checkpointAt(f.ctx, f.user(n), source, "", math.MaxUint64)
	require.NoError(f, err)
	require.True(f, found)
	power, err := shared.ParseAmount(row.Power)
	require.NoError(f, err)
	return power, row.Shares
}

func (f *operatorFixture) delegate(from, to int, amount uint64) error {
	_, err := f.msg.Delegate(f.ctx, &types.MsgDelegate{DelegatorAddress: f.user(from), ValidatorAddress: f.user(to), Amount: shared.NewAmount(amount)})
	return err
}

func (f *operatorFixture) undelegate(from, to int, amount uint64) error {
	_, err := f.msg.Undelegate(f.ctx, &types.MsgUndelegate{DelegatorAddress: f.user(from), ValidatorAddress: f.user(to), Amount: shared.NewAmount(amount)})
	return err
}

func (f *operatorFixture) redelegate(who, from, to int, amount uint64) error {
	_, err := f.msg.Redelegate(f.ctx, &types.MsgRedelegate{
		DelegatorAddress: f.user(who), SourceValidatorAddress: f.user(from), DestinationValidatorAddress: f.user(to), Amount: shared.NewAmount(amount),
	})
	return err
}

func (f *operatorFixture) withdraw(n int) uint64 {
	amount, _, err := f.k.withdrawOperatorUnbonded(f.ctx, opAddr(n))
	require.NoError(f, err)
	if amount > 0 {
		require.NoError(f, f.host.SendCoinsFromModuleToAccount(f.ctx, types.ModuleName, opAddr(n), operatorCoins(amount)))
	}
	return amount
}

func (f *operatorFixture) slash(n int, bps uint32, faultTime uint64) uint64 {
	taken, err := f.k.SlashValidatorStake(f.ctx, opAddr(n), bps, faultTime)
	require.NoError(f, err)
	return taken
}

func (f *operatorFixture) now() uint64 { return uint64(f.ctx.BlockTime().Unix()) }
func (f *operatorFixture) today() uint64 {
	return f.now() / operatorDaySeconds
}
func (f *operatorFixture) pass(d time.Duration) {
	f.ctx = f.ctx.WithBlockTime(f.ctx.BlockTime().Add(d)).WithBlockHeight(f.ctx.BlockHeight() + 1)
}

const opDay = 24 * time.Hour

func (f *operatorFixture) endBlock() {
	modulekit.RunSteps(f.ctx, f.k.operatorSteps(), func(_ context.Context, step string, err error) { f.Errorf("%s: %v", step, err) })
}

func (f *operatorFixture) book(n int) *validatorBook {
	book, _, err := f.k.loadValidator(f.ctx, f.user(n))
	require.NoError(f, err)
	return book
}

func (f *operatorFixture) value(who, validator int) uint64 {
	shares, err := f.k.delegationShares(f.ctx, f.user(who), f.user(validator))
	require.NoError(f, err)
	book := f.book(validator)
	return sharesValue(shares, book.delegated, book.shares)
}

func (f *operatorFixture) sharesOn(who, validator int, day uint64) string {
	shares, err := f.k.SharesOn(f.ctx, opAddr(who), opAddr(validator), day)
	require.NoError(f, err)
	return shares
}

func dumpStore(ctx sdk.Context, key storetypes.StoreKey, skip ...byte) map[string]string {
	rows := map[string]string{}
	iter := ctx.KVStore(key).Iterator(nil, nil)
	defer iter.Close()
	for ; iter.Valid(); iter.Next() {
		skipped := false
		for _, prefix := range skip {
			skipped = skipped || iter.Key()[0] == prefix
		}
		if !skipped {
			rows[string(iter.Key())] = string(iter.Value())
		}
	}
	return rows
}

// check verifies the book: every coin of the module belongs to a row, shares add
// up, and an exported chain imports to the same store.
func (f *operatorFixture) check() {
	f.Helper()
	gs, err := f.k.ExportGenesis(f.ctx)
	require.NoError(f, err)
	total := new(big.Int)
	add := func(amounts ...shared.Amount) {
		for _, amount := range amounts {
			value, err := shared.ParseAmount(amount)
			require.NoError(f, err)
			total.Add(total, units(value))
		}
	}
	addEntries := func(entries []types.UnbondingEntry) {
		for _, entry := range entries {
			add(entry.Amount)
		}
	}
	for _, row := range gs.GatewayStakes {
		add(row.Real)
		addEntries(row.Unbonding)
	}
	worth := map[string]uint64{}
	for _, row := range gs.Delegations {
		book, err := f.k.ValidatorStakes.Get(f.ctx, row.ValidatorAddress)
		require.NoError(f, err)
		parsed, err := parseValidator(book)
		require.NoError(f, err)
		shares, err := parseShares(row.Shares)
		require.NoError(f, err)
		worth[row.ValidatorAddress] += sharesValue(shares, parsed.delegated, parsed.shares)
	}
	for _, row := range gs.ValidatorStakes {
		add(row.SelfReal, row.DelegatedTotal)
		addEntries(row.Unbonding)
		delegated, _ := shared.ParseAmount(row.DelegatedTotal)
		require.LessOrEqual(f, worth[row.ValidatorAddress], delegated)
	}
	for _, row := range gs.DelegationUnbondings {
		addEntries(row.Entries)
	}
	require.Equal(f, total.Uint64(), f.host.money[types.ModuleName], "every coin has an owner")
	require.NoError(f, f.k.CheckVotingPower(f.ctx), "the snapshots were told of every change")
	require.NoError(f, f.k.EnsureBootstrapInvariant(f.ctx))
	f.checkDepartures(gs)
	require.Equal(f, f.host.fund, f.host.money[hubtypes.SecurityFundModuleName])

	copied, ctx, key := newOperatorKeeper(f.T, f.host)
	ctx = ctx.WithBlockHeight(f.ctx.BlockHeight() + 1)
	require.NoError(f, copied.InitGenesis(ctx, *gs))
	again, err := copied.ExportGenesis(ctx)
	require.NoError(f, err)
	first, err := gs.Marshal()
	require.NoError(f, err)
	second, err := again.Marshal()
	require.NoError(f, err)
	require.Equal(f, first, second)
	// 59-61: work queues that are not part of the exported state.
	require.Equal(f, dumpStore(f.ctx, f.key, 59, 60, 61), dumpStore(ctx, key, 59, 60, 61), "the indexes follow from the rows")
}

// checkDepartures compares the sums a slash uses with the rows themselves.
func (f *operatorFixture) checkDepartures(gs *types.GenesisState) {
	f.Helper()
	iter, err := f.k.Departures.Iterate(f.ctx, nil)
	require.NoError(f, err)
	entries, err := iter.Values()
	require.NoError(f, err)
	for _, row := range gs.ValidatorStakes {
		for _, ago := range []uint64{100, 90_000, 1_700_000, f.now()} {
			since, want := f.now()-ago, uint64(0)
			for _, entry := range entries {
				if entry.SourceValidatorAddress == row.ValidatorAddress && entry.StartTime > since && entry.MatureTime > f.now() {
					amount, err := shared.ParseAmount(entry.Amount)
					require.NoError(f, err)
					want += amount
				}
			}
			got, err := f.k.departedSince(f.ctx, row.ValidatorAddress, since, f.now())
			require.NoError(f, err)
			require.Equal(f, want, got, "since %d seconds ago", ago)
		}
	}
}

func TestGatewayStakeLifecycle(t *testing.T) {
	f := newOperatorFixture(t)
	f.deposit(1, opGateway, opThreshold-1)
	may, err := f.k.GatewayMayDispatch(f.ctx, opAddr(1))
	require.NoError(t, err)
	require.False(t, may, "one uto1 below the threshold")
	f.deposit(1, opGateway, 1)
	may, err = f.k.GatewayMayDispatch(f.ctx, opAddr(1))
	require.NoError(t, err)
	require.True(t, may)

	id, mature, err := f.k.requestOperatorUnbond(f.ctx, opAddr(1), opGateway, 100)
	require.NoError(t, err)
	require.Equal(t, uint64(1), id)
	require.Equal(t, f.now()+21*operatorDaySeconds, mature)
	next, err := f.k.NextUnbondingID.Get(f.ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(2), next)
	may, err = f.k.GatewayMayDispatch(f.ctx, opAddr(1))
	require.NoError(t, err)
	require.False(t, may, "unbonding stake does not count")
	_, _, err = f.k.requestOperatorUnbond(f.ctx, opAddr(1), opGateway, opThreshold)
	require.ErrorIs(t, err, types.ErrOperatorStake)

	// A later parameter change does not move the mature time.
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	params.GatewayUnbondDays = 30
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	f.pass(21*opDay - time.Second)
	require.Zero(t, f.withdraw(1))
	f.pass(time.Second)
	require.Equal(t, mature, f.now())
	f.host.openOrders[f.user(1)] = mature - 1
	require.Zero(t, f.withdraw(1), "an order from before the mature time holds the entry back")
	f.host.openOrders[f.user(1)] = mature // the gateway is busy, but only with later orders
	require.Equal(t, uint64(100), f.withdraw(1))
	require.Zero(t, f.withdraw(1))
	f.check()
}

func (f *operatorFixture) setThreshold(units uint64) {
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(f, err)
	params.SingleCardAverageBond, params.OperatorThresholdMultiple = shared.NewAmount(units), 1
	require.NoError(f, f.k.Params.Set(f.ctx, params))
}

func TestRaisedThresholdDoesNotReachBack(t *testing.T) {
	for _, role := range []types.StakeRole{opGateway, opValidator} {
		t.Run(role.String(), func(t *testing.T) {
			f := newOperatorFixture(t)
			for n := 1; n <= 3; n++ {
				f.validator(n, 0)
			}
			meets := func(n int) bool {
				if role == opGateway {
					may, err := f.k.GatewayMayDispatch(f.ctx, opAddr(n))
					require.NoError(t, err)
					return may
				}
				_, eligible, err := f.k.RewardSigner(f.ctx, opAddr(n))
				require.NoError(t, err)
				return eligible
			}
			unbond := func(n int, amount uint64) error {
				_, _, err := f.k.requestOperatorUnbond(f.ctx, opAddr(n), role, amount)
				return err
			}
			f.setThreshold(100)
			f.deposit(1, role, 120)
			f.deposit(2, role, 99)
			f.setThreshold(200)
			f.deposit(3, role, 120)
			require.True(t, meets(1), "it met the threshold of its time")
			require.False(t, meets(2), "it never did")
			require.False(t, meets(3), "a newcomer needs the new one")

			gs, err := f.k.ExportGenesis(f.ctx)
			require.NoError(t, err)
			require.Equal(t, []types.OperatorFloor{{Address: f.user(1), Role: role, Amount: shared.NewAmount(100)}}, gs.OperatorFloors)
			f.check()

			require.ErrorIs(t, unbond(1, 1), types.ErrOperatorStake)
			f.deposit(1, role, 5)
			require.True(t, meets(1), "a deposit does not lose the line")
			require.ErrorIs(t, unbond(1, 5), types.ErrOperatorStake)
			require.NoError(t, unbond(3, 1), "without a line to keep nothing is locked")

			// From above the new threshold it may go down, but then loses the line.
			f.deposit(1, role, 100)
			require.NoError(t, unbond(1, 25))
			require.True(t, meets(1))
			require.NoError(t, unbond(1, 1))
			require.False(t, meets(1))

			// Everything can always leave; coming back needs the new threshold.
			f.setThreshold(150)
			f.deposit(1, role, 1)
			f.setThreshold(500)
			require.True(t, meets(1))
			require.NoError(t, unbond(1, 200))
			require.False(t, meets(1))
			f.deposit(1, role, 200)
			require.False(t, meets(1))
			f.check()
		})
	}
}

func TestSlashBelowTheKeptLine(t *testing.T) {
	f := newOperatorFixture(t)
	f.setThreshold(100)
	f.validator(1, 120)
	f.setThreshold(200)
	eligible := func() bool {
		_, ok, err := f.k.RewardSigner(f.ctx, opAddr(1))
		require.NoError(t, err)
		return ok
	}
	require.Equal(t, uint64(12), f.slash(1, 1_000, f.now()))
	require.True(t, eligible())
	require.Equal(t, uint64(10), f.slash(1, 1_000, f.now())) // 98 left
	require.False(t, eligible())
	f.deposit(1, opValidator, 50)
	require.False(t, eligible(), "the line is gone")
}

func TestValidatorDepositReplacesBootstrap(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 0)
	f.lend(1, 70)
	response, err := f.k.depositOperatorStake(f.ctx, opAddr(1), opValidator, 100)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(100), response.Real)
	require.Equal(t, shared.NewAmount(0), response.Bootstrap)
	require.Equal(t, shared.NewAmount(70), response.BootstrapReplaced)
	power, _ := f.recorded(1, types.VotingPowerSource_VOTING_POWER_SOURCE_VALIDATOR_SELF)
	require.Equal(t, uint64(100), power)
	_, err = f.k.depositOperatorStake(f.ctx, opAddr(1), types.StakeRole_STAKE_ROLE_CHANNEL, 1)
	require.ErrorIs(t, err, types.ErrOperatorInput)
}

func TestExpiredBootstrapFundsGetNoNewOrder(t *testing.T) {
	f := newOperatorFixture(t)
	f.setThreshold(100)
	f.deposit(1, opGateway, 60)
	f.deposit(2, opGateway, 100)
	f.lendAs(opGateway, 1, 40)
	f.lendAs(opGateway, 2, 40)
	meets := func(n int) bool {
		may, err := f.k.GatewayMayDispatch(f.ctx, opAddr(n))
		require.NoError(t, err)
		view, err := f.q.GatewayStake(f.ctx, &types.QueryGatewayStakeRequest{GatewayAddress: f.user(n)})
		require.NoError(t, err)
		require.Equal(t, may, view.MeetsThreshold)
		return may
	}
	require.True(t, meets(1))
	require.True(t, meets(2))
	f.pass(31 * opDay)
	require.False(t, meets(1), "it needs the expired funds")
	require.True(t, meets(2), "its own money is enough")
	f.deposit(1, opGateway, 40)
	require.True(t, meets(1))
}

// breakRow makes a stored value unreadable.
func breakRow[K, V any](f *operatorFixture, prefix collections.Prefix, rows collections.Map[K, V], key K) {
	raw, err := collections.EncodeKeyWithPrefix(prefix, rows.KeyCodec(), key)
	require.NoError(f, err)
	require.True(f, f.ctx.KVStore(f.key).Has(raw))
	f.ctx.KVStore(f.key).Set(raw, []byte{0xff})
}

// badBlock ends a block in which some rows are expected to fail and returns how
// many were reported.
func (f *operatorFixture) badBlock() (skipped int) {
	ctx := f.ctx.WithLogger(log.NewNopLogger()).WithEventManager(sdk.NewEventManager())
	modulekit.RunSteps(ctx, f.k.operatorSteps(), func(_ context.Context, step string, err error) { f.Errorf("%s: %v", step, err) })
	for _, event := range ctx.EventManager().Events() {
		if event.Type == eventOperatorRowSkipped {
			skipped++
		}
	}
	return skipped
}

func TestBadRedelegationDoesNotStopTheQueue(t *testing.T) {
	for name, spoil := range map[string]func(f *operatorFixture, id uint64){
		"missing":    func(f *operatorFixture, id uint64) { require.NoError(f, f.k.Redelegations.Remove(f.ctx, id)) },
		"unreadable": func(f *operatorFixture, id uint64) { breakRow(f, types.RedelegationsPrefix, f.k.Redelegations, id) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newOperatorFixture(t)
			for n := 1; n <= 3; n++ {
				f.validator(n, 1_000)
			}
			for who := 4; who <= 6; who++ {
				require.NoError(t, f.delegate(who, 1, 100))
				require.NoError(t, f.redelegate(who, 1, 2, 100))
			}
			first, err := f.k.NextUnbondingID.Get(f.ctx)
			require.NoError(t, err)
			spoil(f, first-3)
			require.NoError(t, f.undelegate(4, 2, 50), "its owner is not locked in")
			f.pass(21 * opDay)
			fault := f.now()
			require.Equal(t, 1, f.badBlock())
			iter, err := f.k.RedelegationQueue.Iterate(f.ctx, nil)
			require.NoError(t, err)
			left, err := iter.Keys()
			require.NoError(t, err)
			require.Empty(t, left)
			gs, err := f.k.ExportGenesis(f.ctx)
			require.NoError(t, err)
			require.Empty(t, gs.Redelegations)
			require.Zero(t, f.badBlock(), "reported once")

			// A slash of the source reaches none of them, and later ones still work.
			require.Equal(t, uint64(100), f.slash(1, 1_000, fault-1))
			require.Equal(t, uint64(100), f.value(5, 2))
			require.Equal(t, uint64(50), f.value(4, 2))
			require.NoError(t, f.redelegate(5, 2, 3, 100))
			f.pass(21 * opDay)
			require.Zero(t, f.badBlock())
		})
	}
}

func TestBadCheckpointDoesNotStopThePruning(t *testing.T) {
	for name, spoil := range map[string]func(f *operatorFixture, key checkpointKey){
		"missing": func(f *operatorFixture, key checkpointKey) {
			require.NoError(f, f.k.DelegationCheckpoints.Remove(f.ctx, key))
		},
		"unreadable": func(f *operatorFixture, key checkpointKey) {
			breakRow(f, types.DelegationCheckpointsPrefix, f.k.DelegationCheckpoints, key)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOperatorFixture(t)
			f.validator(1, 1_000)
			for who := 2; who <= 4; who++ {
				require.NoError(t, f.delegate(who, 1, 100))
			}
			f.pass(opDay)
			day := f.today()
			for who := 2; who <= 4; who++ {
				require.NoError(t, f.delegate(who, 1, 1))
			}
			spoil(f, collections.Join3(f.user(2), f.user(1), day+1))
			f.host.oldest = day + 1
			require.Equal(t, 1, f.badBlock())
			require.Zero(t, f.badBlock())
			for who := 3; who <= 4; who++ {
				require.Equal(t, "0", f.sharesOn(who, 1, day), "pruned")
				require.Equal(t, "101", f.sharesOn(who, 1, day+1))
			}
			// The next change of the same delegation takes the bad one along.
			f.pass(opDay)
			require.NoError(t, f.delegate(2, 1, 1))
			f.host.oldest = day + 2
			require.Zero(t, f.badBlock())
			require.Equal(t, "0", f.sharesOn(2, 1, day+1))
			require.Equal(t, "102", f.sharesOn(2, 1, day+2))
			f.check()
		})
	}
}

func TestBadRowsDoNotStopASlash(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 100)
	f.validator(2, 100)
	f.validator(3, 100)
	fault := f.now()
	f.pass(time.Minute)
	for who := 4; who <= 5; who++ {
		require.NoError(t, f.delegate(who, 1, 500))
		require.NoError(t, f.undelegate(who, 1, 500))
	}
	require.NoError(t, f.delegate(6, 2, 500))
	require.NoError(t, f.undelegate(6, 2, 500))
	breakRow(f, departuresPrefix, f.k.Departures, collections.Join3(f.user(1), f.now(), uint64(1)))
	require.Equal(t, uint64(100), f.slash(1, 10_000, fault))
	require.Equal(t, uint64(100), f.slash(2, 10_000, fault))
	require.Equal(t, 1, f.badBlock())
	require.Equal(t, uint64(1_200), f.host.fund, "delegators 5 and 6 are charged")

	// A job that cannot be read is given up; it must not hold any money.
	require.NoError(t, f.delegate(6, 3, 500))
	require.NoError(t, f.undelegate(6, 3, 500))
	require.Equal(t, uint64(100), f.slash(3, 10_000, fault))
	breakRow(f, slashJobsPrefix, f.k.SlashJobs, f.user(3))
	require.Equal(t, 1, f.badBlock())
	pending, err := f.k.anySlashJob(f.ctx)
	require.NoError(t, err)
	require.False(t, pending)
	f.pass(21 * opDay)
	require.Equal(t, uint64(500), f.withdraw(6))
	require.Equal(t, uint64(500), f.withdraw(4))
}

func TestBadValidatorRowDoesNotStopTheExits(t *testing.T) {
	f := newOperatorFixture(t)
	for n := 1; n <= 3; n++ {
		name := f.validator(n, 10)
		record := f.host.validators[name]
		record.DelegatorShares = sdkmath.LegacyZeroDec()
		f.host.validators[name] = record
	}
	breakRow(f, types.ValidatorStakesPrefix, f.k.ValidatorStakes, f.user(1))
	require.Equal(t, 1, f.badBlock())
	require.True(t, f.book(2).row.Exited)
	require.True(t, f.book(3).row.Exited)
}

func TestUnbondingEntryLimit(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 1_000)
	require.NoError(t, f.delegate(2, 1, 1_000))
	for range maxOperatorEntries {
		_, _, err := f.k.requestOperatorUnbond(f.ctx, opAddr(1), opValidator, 1)
		require.NoError(t, err)
		require.NoError(t, f.undelegate(2, 1, 1))
	}
	_, _, err := f.k.requestOperatorUnbond(f.ctx, opAddr(1), opValidator, 1)
	require.ErrorIs(t, err, types.ErrTooManyEntries)
	require.ErrorIs(t, f.undelegate(2, 1, 1), types.ErrTooManyEntries)
	require.NoError(t, f.k.RetireValidator(f.ctx, opAddr(1)), "retiring ignores the limit")
	f.pass(21 * opDay)
	require.Equal(t, uint64(1_000), f.withdraw(1))
	require.Equal(t, uint64(100), f.withdraw(2))
	f.check()
}

func TestDelegationCapBoundary(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 100)
	f.lend(1, 40)
	require.NoError(t, f.delegate(2, 1, 999))
	require.NoError(t, f.delegate(3, 1, 1), "exactly ten times the real stake, bootstrap funds left out")
	cached := f.ctx
	cacheCtx, _ := f.ctx.CacheContext()
	f.ctx = cacheCtx
	before := f.host.money[types.ModuleName]
	require.ErrorIs(t, f.delegate(3, 1, 1), types.ErrDelegationCap)
	f.host.money[types.ModuleName], f.host.money[f.user(3)] = before, f.host.money[f.user(3)]+1
	f.ctx = cached

	// Own stake may leave; the delegations stay, and count only up to the cap.
	f.pass(opDay)
	_, _, err := f.k.requestOperatorUnbond(f.ctx, opAddr(1), opValidator, 60)
	require.NoError(t, err)
	weighted, err := f.k.ValidatorWeightedStake(f.ctx, opAddr(1))
	require.NoError(t, err)
	require.Equal(t, uint64(80+400), weighted, "the bootstrap funds earn, but bring no delegation")
	capacity, err := f.q.DelegationCapacity(f.ctx, &types.QueryDelegationCapacityRequest{ValidatorAddress: f.user(1)})
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(0), capacity.Remaining)
	require.Equal(t, shared.NewAmount(400), capacity.Cap)
	require.Equal(t, shared.NewAmount(1_000), capacity.DelegatedTotal)
	f.check()
}

func TestDelegateNeedsAValidator(t *testing.T) {
	f := newOperatorFixture(t)
	name := f.validator(1, 100)
	registered := f.host.validators[name]
	delete(f.host.validators, name)
	require.ErrorIs(t, f.delegate(2, 1, 1), types.ErrValidatorUnavailable, "own stake alone makes no validator")
	require.ErrorIs(t, f.delegate(2, 1, 0), types.ErrOperatorInput)
	f.host.validators[name] = registered
	require.NoError(t, f.delegate(2, 1, 1))
	require.ErrorIs(t, f.undelegate(2, 1, 2), types.ErrOperatorStake)
	require.ErrorIs(t, f.redelegate(2, 1, 1, 1), types.ErrOperatorInput)
	f.k.SetOperatorLinks(nil, nil)
	require.ErrorIs(t, f.delegate(2, 1, 1), types.ErrNotImplemented)
	require.NoError(t, f.undelegate(2, 1, 1), "leaving needs nobody's help")
}

func TestSharesCountFromTheNextDay(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 1_000)
	f.validator(2, 1_000)
	require.NoError(t, f.delegate(3, 1, 100))
	day := f.today()
	f.pass(opDay)
	require.NoError(t, f.delegate(4, 1, 300))
	require.NoError(t, f.delegate(4, 1, 50))
	require.NoError(t, f.redelegate(3, 1, 2, 40))
	require.NoError(t, f.undelegate(3, 1, 60))

	require.Equal(t, "0", f.sharesOn(3, 1, day), "the day it was made")
	require.Equal(t, "100", f.sharesOn(3, 1, day+1), "still earns on the day it leaves")
	require.Equal(t, "0", f.sharesOn(3, 1, day+2))
	require.Equal(t, "0", f.sharesOn(3, 2, day+1))
	require.Equal(t, "40", f.sharesOn(3, 2, day+2))
	require.Equal(t, "0", f.sharesOn(4, 1, day+1), "adding today earns nothing today")
	require.Equal(t, "350", f.sharesOn(4, 1, day+2))
	require.Equal(t, "350", f.sharesOn(4, 1, day+900))

	// The snapshot at the start of the next day matches the shares of that day.
	f.pass(opDay)
	_, delegated, total, _, err := f.k.ValidatorDaySnapshot(f.ctx, opAddr(1))
	require.NoError(t, err)
	require.Equal(t, uint64(350), delegated)
	require.Equal(t, "350", total)

	starts, err := f.k.DelegationStarts(f.ctx, opAddr(3))
	require.NoError(t, err)
	require.ElementsMatch(t, []types.DelegationStart{{Validator: opAddr(1), FirstDay: day + 1}, {Validator: opAddr(2), FirstDay: day + 2}}, starts)

	// Pruning removes only what no claimable day reads.
	f.host.oldest = day + 1
	f.endBlock()
	require.Equal(t, "100", f.sharesOn(3, 1, day+1))
	f.host.oldest = day + 2
	f.endBlock()
	require.Equal(t, "0", f.sharesOn(3, 1, day+1))
	require.Equal(t, "40", f.sharesOn(3, 2, day+2))
	require.Equal(t, "350", f.sharesOn(4, 1, day+2))
	starts, err = f.k.DelegationStarts(f.ctx, opAddr(3))
	require.NoError(t, err)
	require.Len(t, starts, 1)
	f.check()
}

func TestSlashTakesTheValidatorFirst(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 1_000)
	f.lend(1, 100)
	require.NoError(t, f.delegate(2, 1, 9_000))
	require.NoError(t, f.delegate(3, 1, 1_000))
	_, _, err := f.k.requestOperatorUnbond(f.ctx, opAddr(1), opValidator, 400)
	require.NoError(t, err)
	// Base 600 + 400 + 100 + 10,000 = 11,100. 5% is 555, all of it own real stake.
	require.Equal(t, uint64(555), f.slash(1, 500, f.now()))
	book := f.book(1)
	require.Equal(t, uint64(45), book.real)
	require.Equal(t, uint64(10_000), book.delegated)
	require.Equal(t, uint64(9_000), f.value(2, 1))

	// Base 10,545; 20% is 2,109: 45 real, 400 unbonding, 100 bootstrap, 1,564 delegated.
	require.Equal(t, uint64(2_109), f.slash(1, 2_000, f.now()))
	book = f.book(1)
	require.Zero(t, book.real+book.bootstrap)
	require.Empty(t, book.row.Unbonding)
	require.Equal(t, uint64(8_436), book.delegated)
	require.Equal(t, "10000", book.shares.String(), "a slash leaves the shares alone")
	require.Equal(t, uint64(7_592), f.value(2, 1)) // 9,000 * 0.8436 = 7,592.4
	require.Equal(t, uint64(843), f.value(3, 1))
	require.Equal(t, uint64(555+2_109-100), f.host.fund, "bootstrap funds never leave their pool")
	power, shares := f.recorded(1, types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATED_TO_VALIDATOR)
	require.Equal(t, uint64(8_436), power)
	require.Equal(t, "10000", shares)
	require.Len(t, f.host.bonded, 1, "the consensus set is not touched")
	eligible, err := f.k.RewardValidators(f.ctx)
	require.NoError(t, err)
	require.Empty(t, eligible, "it only stops earning")
	f.check()
}

func TestDoubleSignPaidWithBootstrapFundsBars(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 100)
	f.lend(1, 100)
	f.slash(1, 5_000, f.now())
	listed, err := f.k.Blacklist.Has(f.ctx, f.user(1))
	require.NoError(t, err)
	require.False(t, listed, "its own money was enough")
	f.slash(1, 5_000, f.now())
	f.slash(1, 5_000, f.now())
	entry, err := f.k.Blacklist.Get(f.ctx, f.user(1))
	require.NoError(t, err)
	require.Equal(t, blacklistReasonDoubleSign, entry.Reason)
	require.Zero(t, f.book(1).bootstrap, "the rest goes back to the pool")
}

func TestExpiredBootstrapFundsEarnNothing(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, opThreshold-10)
	f.validator(2, opThreshold)
	f.lend(1, 10)
	f.lend(2, 10)
	eligible := func() []sdk.AccAddress {
		list, err := f.k.RewardValidators(f.ctx)
		require.NoError(t, err)
		return list
	}
	require.Len(t, eligible(), 2)
	f.pass(31 * opDay)
	require.Equal(t, []sdk.AccAddress{opAddr(2)}, eligible())
	_, ok, err := f.k.RewardSigner(f.ctx, opAddr(1))
	require.NoError(t, err)
	require.False(t, ok)
	self, _, _, _, err := f.k.ValidatorDaySnapshot(f.ctx, opAddr(2))
	require.NoError(t, err)
	require.Equal(t, opThreshold, self)
	weighted, err := f.k.ValidatorWeightedStake(f.ctx, opAddr(2))
	require.NoError(t, err)
	require.Equal(t, opThreshold, weighted)
}

func TestBadValidatorRowCostsOnlyItsOwnReward(t *testing.T) {
	f := newOperatorFixture(t)
	for n := 1; n <= 3; n++ {
		f.validator(n, opThreshold)
	}
	breakRow(f, types.ValidatorStakesPrefix, f.k.ValidatorStakes, f.user(2))
	f.ctx = f.ctx.WithLogger(log.NewNopLogger())
	list, err := f.k.RewardValidators(f.ctx)
	require.NoError(t, err)
	require.Equal(t, []sdk.AccAddress{opAddr(1), opAddr(3)}, list)
	_, ok, err := f.k.RewardSigner(f.ctx, opAddr(2))
	require.NoError(t, err)
	require.False(t, ok)
	_, ok, err = f.k.RewardSigner(f.ctx, opAddr(3))
	require.NoError(t, err)
	require.True(t, ok)
}

func TestBadRowDoesNotHoldOtherWithdrawals(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 100)
	f.validator(2, 100)
	f.deposit(3, opGateway, 50)
	for validator := 1; validator <= 2; validator++ {
		require.NoError(t, f.delegate(3, validator, 10))
		require.NoError(t, f.undelegate(3, validator, 10))
	}
	_, _, err := f.k.requestOperatorUnbond(f.ctx, opAddr(3), opGateway, 50)
	require.NoError(t, err)
	f.pass(21 * opDay)
	breakRow(f, types.DelegationUnbondingsPrefix, f.k.DelegationUnbondings, collections.Join(f.user(3), f.user(1)))
	f.ctx = f.ctx.WithLogger(log.NewNopLogger())
	require.Equal(t, uint64(60), f.withdraw(3))
	require.Zero(t, f.withdraw(3))
}

// TestSlashCostDoesNotGrowWithTheLeavers slashes a validator that few and that
// very many small delegations left after the fault.
func TestSlashCostDoesNotGrowWithTheLeavers(t *testing.T) {
	cost := func(rounds int) uint64 {
		f := newOperatorFixture(t)
		f.validator(1, 1_000)
		fault := f.now()
		for round := range rounds {
			f.pass(37 * time.Second)
			for range 10 {
				require.NoError(t, f.delegate(10+round%100, 1, 1))
				require.NoError(t, f.undelegate(10+round%100, 1, 1))
			}
		}
		ctx := f.ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())
		_, err := f.k.SlashValidatorStake(ctx, opAddr(1), 5_000, fault)
		require.NoError(t, err)
		return ctx.GasMeter().GasConsumed()
	}
	few, many := cost(20), cost(300)
	t.Logf("gas: %d for 200 leavers, %d for 3,000", few, many)
	require.Less(t, many, 1_000_000+few)
	require.Less(t, many, 10*few)
}

// TestRedelegatedMoneyWaitsForTheSlash follows a delegator from a slashed
// validator into unbonding at another one, matured before the slash reached it.
func TestRedelegatedMoneyWaitsForTheSlash(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 100)
	f.validator(2, 100)
	f.validator(4, 100)
	fault := f.now()
	f.pass(time.Second)
	for who := 10; who < 13; who++ {
		require.NoError(t, f.delegate(who, 1, 100))
		for range maxOperatorEntries {
			require.NoError(t, f.undelegate(who, 1, 1))
		}
	}
	require.NoError(t, f.delegate(3, 1, 200))
	require.NoError(t, f.redelegate(3, 1, 2, 200))
	require.NoError(t, f.undelegate(3, 2, 150))
	f.pass(21*opDay - time.Second)
	require.Equal(t, uint64(100), f.slash(1, 10_000, fault))
	f.pass(time.Second)
	require.Zero(t, f.withdraw(3), "matured, but the slash has yet to reach it")
	require.ErrorIs(t, f.redelegate(3, 2, 4, 50), types.ErrRedelegationLocked)
	for range 3 {
		f.endBlock()
	}
	require.Equal(t, uint64(100+300+200), f.host.fund, "nobody got away")
	require.Zero(t, f.withdraw(3))
	f.check()
}

func TestSlashReachesWhatLeftAfterTheFault(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 1_000)
	f.validator(2, 1_000)
	for who := 3; who <= 7; who++ {
		require.NoError(t, f.delegate(who, 1, 1_000))
	}
	require.NoError(t, f.undelegate(3, 1, 1_000)) // before the fault
	f.pass(time.Minute)
	fault := f.now()
	f.pass(time.Minute)
	require.NoError(t, f.undelegate(4, 1, 1_000))
	require.NoError(t, f.redelegate(5, 1, 2, 1_000))
	require.NoError(t, f.redelegate(6, 1, 2, 1_000))
	require.NoError(t, f.undelegate(6, 2, 600))
	f.check()

	// Base 1,000 + 1,000 + 3,000 = 5,000; half is 2,500: 1,000 own, then 1,500 of
	// the delegators' 4,000, which is 37.5% of each.
	require.Equal(t, uint64(1_000+375), f.slash(1, 5_000, fault))
	_, err := f.k.SlashValidatorStake(f.ctx, opAddr(1), 5_000, fault)
	require.ErrorIs(t, err, types.ErrSlashPending)
	require.NoError(t, f.undelegate(7, 1, 100)) // after the slash: charged already
	f.endBlock()
	pending, err := f.k.anySlashJob(f.ctx)
	require.NoError(t, err)
	require.False(t, pending)

	require.Equal(t, uint64(1_000+4*375), f.host.fund)
	require.Equal(t, uint64(525), f.value(7, 1))
	require.Equal(t, uint64(625), f.value(5, 2))
	// 400 stayed in shares and pay the 375; the unbonding part is not touched.
	require.Equal(t, uint64(25), f.value(6, 2))
	f.check()
	f.pass(21 * opDay)
	f.endBlock()
	require.Equal(t, uint64(1_000), f.withdraw(3), "left before the fault")
	require.Equal(t, uint64(625), f.withdraw(4))
	require.Equal(t, uint64(600), f.withdraw(6))
	require.Equal(t, uint64(100), f.withdraw(7))
	f.check()
}

func TestSlashFollowsARedelegationIntoUnbonding(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 100)
	f.validator(2, 100)
	require.NoError(t, f.delegate(3, 1, 1_000))
	fault := f.now()
	f.pass(time.Minute)
	require.NoError(t, f.redelegate(3, 1, 2, 1_000))
	require.NoError(t, f.undelegate(3, 2, 1_000))
	require.Equal(t, uint64(100), f.slash(1, 10_000, fault))
	f.endBlock()
	require.Equal(t, uint64(1_100), f.host.fund)
	require.Equal(t, uint64(100), f.book(2).real, "the other validator pays nothing")
	f.pass(22 * opDay)
	require.Zero(t, f.withdraw(3))
	f.check()
}

func TestSlashSparesMaturedStake(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 100)
	require.NoError(t, f.delegate(2, 1, 1_000))
	fault := f.now()
	f.pass(time.Minute)
	_, _, err := f.k.requestOperatorUnbond(f.ctx, opAddr(1), opValidator, 50)
	require.NoError(t, err)
	require.NoError(t, f.undelegate(2, 1, 1_000))
	f.pass(21 * opDay)
	require.Equal(t, uint64(50), f.slash(1, 10_000, fault))
	require.Equal(t, uint64(50), f.withdraw(1))
	require.Equal(t, uint64(1_000), f.withdraw(2))
}

func TestLargeSlashIsSpreadOverBlocks(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 1_000)
	require.NoError(t, f.delegate(8, 1, 77))
	require.NoError(t, f.undelegate(8, 1, 77))
	f.pass(time.Minute)
	fault := f.now()
	f.pass(time.Minute)
	leavers := 5
	for who := 2; who < 2+leavers; who++ {
		require.NoError(t, f.delegate(who, 1, 1_000))
		for range 90 {
			require.NoError(t, f.undelegate(who, 1, 10))
		}
	}
	// 450 entries. Base 1,000 + 5,000; 50% is 3,000, so 2,000 of the delegators' 5,000.
	require.Equal(t, uint64(1_000+200), f.slash(1, 5_000, fault))
	f.pass(22 * opDay)
	require.Zero(t, f.withdraw(2), "entries wait for the slash")
	require.Equal(t, uint64(77), f.withdraw(8), "who left before the fault does not wait")
	for block := 1; block <= 3; block++ {
		f.endBlock()
		pending, err := f.k.anySlashJob(f.ctx)
		require.NoError(t, err)
		require.Equal(t, block < 3, pending)
		f.check() // also between the blocks
	}
	require.Equal(t, uint64(3_000), f.host.fund)
	for who := 2; who < 2+leavers; who++ {
		require.Equal(t, uint64(540), f.withdraw(who))
	}
	f.check()
}

func TestFullSlashClosesTheDelegations(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 100)
	require.NoError(t, f.delegate(2, 1, 1_000))
	require.Equal(t, uint64(1_100), f.slash(1, 10_000, f.now()))
	f.deposit(1, opValidator, 100)
	require.ErrorIs(t, f.delegate(3, 1, 10), types.ErrSharesWorthless)
	require.ErrorIs(t, f.undelegate(2, 1, 1), types.ErrOperatorStake)
	require.Zero(t, f.slash(9, 10_000, f.now()), "nothing at stake")
	_, err := f.k.SlashValidatorStake(f.ctx, opAddr(1), 10_001, f.now())
	require.ErrorIs(t, err, types.ErrOperatorInput)
}

func TestRedelegatedSharesCannotHop(t *testing.T) {
	f := newOperatorFixture(t)
	for n := 1; n <= 3; n++ {
		f.validator(n, 1_000)
	}
	require.NoError(t, f.delegate(4, 1, 1_000))
	require.NoError(t, f.delegate(4, 2, 100))
	require.NoError(t, f.redelegate(4, 1, 2, 500))
	require.ErrorIs(t, f.redelegate(4, 2, 3, 101), types.ErrRedelegationLocked)
	require.NoError(t, f.redelegate(4, 2, 3, 100), "older shares are free")
	require.NoError(t, f.undelegate(4, 2, 200), "the others can still be undelegated")
	carried, locked, err := f.k.carriedRedelegations(f.ctx, f.user(4), f.user(2), f.now())
	require.NoError(t, err)
	require.Len(t, carried, 1)
	require.Equal(t, "300", locked.String())
	f.check()
	f.pass(21 * opDay)
	require.NoError(t, f.redelegate(4, 2, 3, 300), "free once it matured")
	f.endBlock()
	carried, _, err = f.k.carriedRedelegations(f.ctx, f.user(4), f.user(3), f.now())
	require.NoError(t, err)
	require.Len(t, carried, 1)
	f.check()
}

func TestOrderlyExitIsPaidInFull(t *testing.T) {
	f := newOperatorFixture(t)
	name := f.validator(1, 5_000)
	require.NoError(t, f.delegate(2, 1, 700))

	// Jailed, for whatever reason: no exit and no loss.
	record := f.host.validators[name]
	record.Jailed, record.Status, record.Tokens = true, stakingtypes.Unbonding, sdkmath.ZeroInt()
	f.host.validators[name] = record
	f.endBlock()
	require.False(t, f.book(1).row.Exited)
	require.Equal(t, uint64(5_000), f.book(1).real)

	// BurnBondV1 undelegates the whole self-bond.
	record.DelegatorShares = sdkmath.LegacyZeroDec()
	f.host.validators[name] = record
	f.endBlock()
	f.endBlock()
	book := f.book(1)
	require.True(t, book.row.Exited)
	require.Zero(t, book.real)
	require.Len(t, book.row.Unbonding, 1)
	require.Zero(t, f.host.fund, "nobody is punished")
	require.ErrorIs(t, f.delegate(3, 1, 1), types.ErrValidatorUnavailable)
	_, err := f.k.depositOperatorStake(f.ctx, opAddr(1), opValidator, 1)
	require.ErrorIs(t, err, types.ErrValidatorUnavailable)
	require.NoError(t, f.undelegate(2, 1, 700))
	f.pass(21 * opDay)
	require.Equal(t, uint64(5_000), f.withdraw(1))
	require.Equal(t, uint64(700), f.withdraw(2))
	require.Equal(t, opPurse, f.host.money[f.user(1)])
	require.Equal(t, opPurse, f.host.money[f.user(2)])
	f.check()
}

func TestReadmittedValidatorOpensAgain(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 100)
	require.NoError(t, f.k.RetireValidator(f.ctx, opAddr(1)))
	require.ErrorContains(t, f.delegate(2, 1, 1), "has left the validator set")
	f.endBlock()
	require.False(t, f.book(1).row.Exited)
}

func TestExitCheckGoesRound(t *testing.T) {
	f := newOperatorFixture(t)
	for n := range 2*maxExitChecksPerBlock + 1 {
		name := f.validator(n, 10)
		record := f.host.validators[name]
		record.DelegatorShares = sdkmath.LegacyZeroDec()
		f.host.validators[name] = record
	}
	for block := 1; block <= 3; block++ {
		f.endBlock()
		exited := 0
		require.NoError(t, f.k.ValidatorStakes.Walk(f.ctx, nil, func(_ string, row types.ValidatorStake) (bool, error) {
			if row.Exited {
				exited++
			}
			return false, nil
		}))
		require.Equal(t, min(block*maxExitChecksPerBlock, 2*maxExitChecksPerBlock+1), exited)
	}
	set, err := f.k.ExitCursor.Has(f.ctx)
	require.NoError(t, err)
	require.False(t, set)
}

// A validator that closed delegation, or that is jailed, takes nothing new, moves from
// others included. What it holds stays and can leave.
func TestAValidatorThatTakesNoDelegation(t *testing.T) {
	f := newOperatorFixture(t)
	name := f.validator(1, 100)
	f.validator(3, 100)
	require.NoError(t, f.delegate(2, 1, 50))
	require.NoError(t, f.delegate(2, 3, 50))
	view := func() types.ValidatorView {
		page, err := f.q.Validators(f.ctx, &types.QueryValidatorsRequest{})
		require.NoError(t, err)
		for _, v := range page.Validators {
			if v.Stake.ValidatorAddress == name {
				return v
			}
		}
		t.Fatal("not listed")
		return types.ValidatorView{}
	}
	set := func(who string, closed bool) (shared.MutationStatusV1, error) {
		response, err := f.msg.SetDelegationClosed(f.ctx, &types.MsgSetDelegationClosed{ValidatorAddress: who, Closed: closed})
		if err != nil {
			return 0, err
		}
		return response.Status, nil
	}
	jail := func(jailed bool) {
		record := f.host.validators[name]
		record.Jailed = jailed
		f.host.validators[name] = record
	}
	open := view()
	require.True(t, open.AcceptsDelegation)
	require.NotEqual(t, shared.NewAmount(0), open.DelegationRemaining)

	for reason, change := range map[string]func(bool){
		"has closed delegation": func(on bool) {
			status, err := set(name, on)
			require.NoError(t, err)
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, status)
			status, err = set(name, on)
			require.NoError(t, err)
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, status)
		},
		"is jailed": jail,
	} {
		change(true)
		for _, err := range []error{f.delegate(2, 1, 1), f.redelegate(2, 3, 1, 1)} {
			require.ErrorIs(t, err, types.ErrValidatorUnavailable)
			require.ErrorContains(t, err, reason)
		}
		closed := view()
		require.False(t, closed.AcceptsDelegation, reason)
		require.Equal(t, shared.NewAmount(0), closed.DelegationRemaining, reason)
		require.Equal(t, open.Stake.DelegatedTotal, closed.Stake.DelegatedTotal, "what is there stays")
		weight, err := f.k.ValidatorWeightedStake(f.ctx, opAddr(1))
		require.NoError(t, err)
		require.NotZero(t, weight)
		require.NoError(t, f.undelegate(2, 1, 1))
		require.NoError(t, f.redelegate(2, 1, 3, 1))
		f.check()
		change(false)
		require.NoError(t, f.delegate(2, 1, 2))
	}
	_, err := set(name, true)
	require.NoError(t, err)
	exported, err := f.k.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.True(t, exported.ValidatorStakes[slices.IndexFunc(exported.ValidatorStakes, func(v types.ValidatorStake) bool { return v.ValidatorAddress == name })].DelegationClosed)
	_, err = set(f.user(9), true)
	require.ErrorIs(t, err, types.ErrOperatorStake)
	_, err = set("nobody", true)
	require.Error(t, err)
}

func TestCommissionTiming(t *testing.T) {
	f := newOperatorFixture(t)
	name := f.validator(1, 100)
	edit := func(bps uint32) (*types.MsgEditCommissionResponse, error) {
		return f.msg.EditCommission(f.ctx, &types.MsgEditCommission{ValidatorAddress: name, CommissionBps: bps})
	}
	current := func() uint32 {
		_, _, _, bps, err := f.k.ValidatorDaySnapshot(f.ctx, opAddr(1))
		require.NoError(t, err)
		return bps
	}
	require.Equal(t, uint32(500), current())
	for _, bps := range []uint32{499, 1_001} {
		_, err := edit(bps)
		require.ErrorIs(t, err, types.ErrCommission)
	}
	response, err := edit(1_000)
	require.NoError(t, err)
	due := f.now() + 7*operatorDaySeconds
	require.Equal(t, due, response.EffectiveTime)
	f.pass(3 * opDay)
	response, err = edit(1_000)
	require.NoError(t, err)
	require.Equal(t, due, response.EffectiveTime, "announcing it again does not restart the notice")
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, response.Status)
	f.pass(4*opDay - time.Second)
	require.Equal(t, uint32(500), current())
	f.pass(time.Second)
	require.Equal(t, uint32(1_000), current())
	response, err = edit(700)
	require.NoError(t, err)
	require.Equal(t, f.now(), response.EffectiveTime)
	require.Equal(t, uint32(700), current(), "a decrease applies at once")
	_, err = edit(900)
	require.NoError(t, err)
	_, err = edit(700)
	require.NoError(t, err)
	f.pass(8 * opDay)
	require.Equal(t, uint32(700), current(), "going back cancels the increase")
	_, err = f.msg.EditCommission(f.ctx, &types.MsgEditCommission{ValidatorAddress: f.user(2), CommissionBps: 600})
	require.ErrorIs(t, err, types.ErrOperatorStake)
	f.check()
}

func TestAutoCompound(t *testing.T) {
	f := newOperatorFixture(t)
	name := f.validator(1, 100)
	set := func(role types.StakeRole, bps uint32) error {
		_, err := f.msg.SetAutoCompound(f.ctx, &types.MsgSetAutoCompound{OwnerAddress: name, Role: role, AutoCompoundBps: bps})
		return err
	}
	require.ErrorIs(t, set(types.StakeRole_STAKE_ROLE_CHANNEL, 1), types.ErrOperatorInput)
	require.ErrorIs(t, set(opValidator, 10_001), types.ErrOperatorInput)
	require.NoError(t, set(opValidator, 2_500))
	f.host.money["emission"] = 1_000
	compound := func(role types.StakeRole) uint64 {
		used, err := f.k.CompoundReward(f.ctx, "emission", opAddr(1), uint32(role), 401)
		require.NoError(t, err)
		return used
	}
	require.Equal(t, uint64(100), compound(opValidator))
	require.Zero(t, compound(opGateway), "each role has its own setting")
	require.Equal(t, uint64(200), f.book(1).real)
	require.NoError(t, set(types.StakeRole_STAKE_ROLE_GPU, 10_000))
	_, err := f.k.CompoundReward(f.ctx, "emission", opAddr(1), uint32(types.StakeRole_STAKE_ROLE_GPU), 1)
	require.ErrorIs(t, err, types.ErrNotImplemented)
	f.check()
	require.NoError(t, f.k.RetireValidator(f.ctx, opAddr(1)))
	require.Zero(t, compound(opValidator), "no new stake after the exit")
	require.NoError(t, set(opValidator, 0))
	has, err := f.k.AutoCompoundSettings.Has(f.ctx, collections.Join(name, uint32(opValidator)))
	require.NoError(t, err)
	require.False(t, has)
}

func TestRewardViews(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, opThreshold)
	f.validator(2, opThreshold-1)
	f.validator(3, opThreshold-5)
	f.lend(3, 5)
	eligible, err := f.k.RewardValidators(f.ctx)
	require.NoError(t, err)
	require.Equal(t, []sdk.AccAddress{opAddr(1), opAddr(3)}, eligible)
	for n, want := range map[int]bool{1: true, 2: false, 3: true} {
		signer, ok, err := f.k.RewardSigner(f.ctx, opAddr(n))
		require.NoError(t, err)
		require.Equal(t, opAddr(n), signer)
		require.Equal(t, want, ok)
	}
	signer, ok, err := f.k.RewardSigner(f.ctx, opAddr(77))
	require.NoError(t, err)
	require.False(t, ok)
	require.Empty(t, signer)
}

func TestOperatorQueries(t *testing.T) {
	f := newOperatorFixture(t)
	for n := 1; n <= 5; n++ {
		f.validator(n, 1_000)
		require.NoError(t, f.delegate(9, n, 100))
	}
	require.NoError(t, f.undelegate(9, 3, 100), "gone but still unbonding")
	seen, after := map[string]bool{}, ""
	for {
		page, err := f.q.Delegations(f.ctx, &types.QueryDelegationsRequest{DelegatorAddress: f.user(9), StartAfter: after, Limit: 2})
		require.NoError(t, err)
		for _, view := range page.Delegations {
			address := view.Delegation.ValidatorAddress
			require.False(t, seen[address])
			seen[address] = true
			if address == f.user(3) {
				require.Equal(t, shared.NewAmount(0), view.Value)
				require.Len(t, view.Unbonding, 1)
			} else {
				require.Equal(t, shared.NewAmount(100), view.Value)
			}
		}
		if after = page.Next; after == "" {
			break
		}
	}
	require.Len(t, seen, 5)
	count, after := 0, ""
	for {
		page, err := f.q.Validators(f.ctx, &types.QueryValidatorsRequest{StartAfter: after, Limit: 2})
		require.NoError(t, err)
		count += len(page.Validators)
		if after = page.Next; after == "" {
			break
		}
	}
	require.Equal(t, 5, count)
	slots, err := f.q.BondSlots(f.ctx, &types.QueryBondSlotsRequest{Address: f.user(1), Role: opValidator})
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(opThreshold-1_000), slots.Shortfall)
	_, err = f.q.BondSlots(f.ctx, &types.QueryBondSlotsRequest{Address: f.user(1), Role: types.StakeRole_STAKE_ROLE_GPU})
	require.Error(t, err)
	gateway, err := f.q.GatewayStake(f.ctx, &types.QueryGatewayStakeRequest{GatewayAddress: f.user(8)})
	require.NoError(t, err)
	require.False(t, gateway.MeetsThreshold)
	_, err = f.q.Validators(f.ctx, &types.QueryValidatorsRequest{StartAfter: "x"})
	require.Error(t, err)
	zero := shared.NewAmount(0)
	positions := types.QueryPositionsResponse{DelegatedTotal: zero, UnbondingTotal: zero}
	require.NoError(t, f.k.addOperatorPositions(f.ctx, f.user(9), &positions))
	require.Equal(t, shared.NewAmount(400), positions.DelegatedTotal)
	require.Equal(t, shared.NewAmount(100), positions.UnbondingTotal)
}

func TestDisabledChainWritesNothing(t *testing.T) {
	f := newOperatorFixture(t)
	a := f.validator(1, 0)
	f.validator(2, 0)
	f.user(3)
	f.host.enabled = false
	before := dumpStore(f.ctx, f.key)
	for name, call := range map[string]func() error{
		"delegate":   func() error { return f.delegate(3, 1, 1) },
		"undelegate": func() error { return f.undelegate(3, 1, 1) },
		"redelegate": func() error { return f.redelegate(3, 1, 2, 1) },
		"commission": func() error {
			_, err := f.msg.EditCommission(f.ctx, &types.MsgEditCommission{ValidatorAddress: a, CommissionBps: 600})
			return err
		},
		"auto compound": func() error {
			_, err := f.msg.SetAutoCompound(f.ctx, &types.MsgSetAutoCompound{OwnerAddress: a, Role: opValidator, AutoCompoundBps: 1})
			return err
		},
		"compound": func() error {
			_, err := f.k.CompoundReward(f.ctx, "emission", opAddr(1), uint32(opValidator), 1)
			return err
		},
	} {
		require.ErrorIs(t, call(), types.ErrDisabled, name)
	}
	require.Zero(t, f.slash(1, 10_000, 0))
	require.NoError(t, f.k.RetireValidator(f.ctx, opAddr(1)))
	may, err := f.k.GatewayMayDispatch(f.ctx, opAddr(1))
	require.NoError(t, err)
	require.True(t, may)
	eligible, err := f.k.RewardValidators(f.ctx)
	require.NoError(t, err)
	require.Empty(t, eligible)
	require.Equal(t, before, dumpStore(f.ctx, f.key))
}

func TestGenesisRefusesABrokenBook(t *testing.T) {
	f := newOperatorFixture(t)
	f.validator(1, 1_000)
	f.validator(2, 1_000)
	require.NoError(t, f.delegate(3, 1, 500))
	require.NoError(t, f.undelegate(3, 1, 100))
	require.NoError(t, f.redelegate(3, 1, 2, 100))
	for name, corrupt := range map[string]func(*types.GenesisState){
		"share sum":        func(gs *types.GenesisState) { gs.Delegations[0].Shares = "7" },
		"no validator row": func(gs *types.GenesisState) { gs.ValidatorStakes = nil },
		"too few shares":   func(gs *types.GenesisState) { gs.ValidatorStakes[0].DelegatedTotal = shared.NewAmount(9_999) },
		"shared id":        func(gs *types.GenesisState) { gs.Redelegations[0].Id = gs.DelegationUnbondings[0].Entries[0].Id },
		"future id":        func(gs *types.GenesisState) { gs.DelegationUnbondings[0].Entries[0].Id = gs.NextUnbondingId },
		"floor of a channel": func(gs *types.GenesisState) {
			gs.OperatorFloors = append(gs.OperatorFloors, types.OperatorFloor{Address: f.user(1), Role: types.StakeRole_STAKE_ROLE_CHANNEL, Amount: shared.NewAmount(1)})
		},
		"floor twice": func(gs *types.GenesisState) {
			floor := types.OperatorFloor{Address: f.user(1), Role: opValidator, Amount: shared.NewAmount(1)}
			gs.OperatorFloors = append(gs.OperatorFloors, floor, floor)
		},
		"bad shares text": func(gs *types.GenesisState) { gs.DelegationCheckpoints[0].Shares = "007" },
	} {
		gs, err := f.k.ExportGenesis(f.ctx)
		require.NoError(t, err)
		corrupt(gs)
		k, ctx, _ := newOperatorKeeper(t, f.host)
		require.Error(t, k.InitGenesis(ctx, *gs), name)
	}
}

// TestRandomOperations runs random messages, slashes and blocks and checks the
// whole book after each block.
func TestRandomOperations(t *testing.T) {
	for seed := int64(1); seed <= 6; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			f, r := newOperatorFixture(t), rand.New(rand.NewSource(seed))
			const validators, users = 4, 10
			for n := range validators {
				f.validator(n, uint64(1+r.Intn(5_000)))
			}
			for n := range users {
				f.user(n)
			}
			supply := func() (total uint64) {
				for _, amount := range f.host.money {
					total += amount
				}
				return total
			}
			whole, slashed := supply(), 0
			for range 150 {
				for range 1 + r.Intn(5) {
					who, to, other := r.Intn(users), r.Intn(validators), r.Intn(validators)
					amount := uint64(1 + r.Intn(3_000))
					if r.Intn(3) == 0 {
						amount = max(f.value(who, to), 1)
					}
					// A failed message must leave no trace, coins included.
					money := maps.Clone(f.host.money)
					outer := f.ctx
					cacheCtx, write := outer.CacheContext()
					f.ctx = cacheCtx
					var err error
					switch r.Intn(12) {
					case 0:
						_, err = f.k.depositOperatorStake(f.ctx, opAddr(to), opValidator, amount)
					case 1:
						_, _, err = f.k.requestOperatorUnbond(f.ctx, opAddr(to), opValidator, amount)
					case 2:
						_, err = f.k.depositOperatorStake(f.ctx, opAddr(who), opGateway, amount)
					case 3:
						_, _, err = f.k.requestOperatorUnbond(f.ctx, opAddr(who), opGateway, amount)
					case 4, 5, 6:
						err = f.delegate(who, to, amount)
					case 7, 8:
						err = f.undelegate(who, to, amount)
					case 9, 10:
						err = f.redelegate(who, to, other, amount)
					case 11:
						f.withdraw(who)
					}
					f.ctx = outer
					if err != nil {
						f.host.money = money
						continue
					}
					write()
				}
				if r.Intn(12) == 0 {
					ago := uint64(r.Intn(10 * int(operatorDaySeconds)))
					if _, err := f.k.SlashValidatorStake(f.ctx, opAddr(r.Intn(validators)), uint32(r.Intn(6_000)), f.now()-ago); err == nil {
						slashed++
					} else {
						require.ErrorIs(t, err, types.ErrSlashPending)
					}
				}
				f.endBlock()
				f.check()
				require.Equal(t, whole, supply())
				f.pass(time.Duration(r.Intn(100_000)) * time.Second)
				if r.Intn(10) == 0 {
					params, err := f.k.Params.Get(f.ctx)
					require.NoError(t, err)
					params.ValidatorUnbondDays = uint32(14 + r.Intn(8))
					require.NoError(t, f.k.Params.Set(f.ctx, params))
				}
				f.host.oldest = f.today() - 20
			}
			require.Positive(t, slashed)
			// Everybody can always leave with what is theirs.
			for who := range users {
				for to := range validators {
					if value := f.value(who, to); value > 0 {
						require.NoError(t, f.undelegate(who, to, value))
					}
				}
				for _, role := range []types.StakeRole{opGateway, opValidator} {
					real := f.book(who).real
					if role == opGateway {
						book, err := f.k.loadGateway(f.ctx, f.user(who))
						require.NoError(t, err)
						real = book.real
					}
					if real > 0 {
						_, _, err := f.k.requestOperatorUnbond(f.ctx, opAddr(who), role, real)
						require.NoError(t, err)
					}
				}
			}
			f.pass(21 * opDay)
			f.endBlock()
			for who := range users {
				f.withdraw(who)
			}
			f.check()
			require.LessOrEqual(t, f.host.money[types.ModuleName], uint64(validators*users), "only rounding dust stays")
		})
	}
}

// TestOperatorMessagesMatchWireVectors runs the wallet vectors of the pinned wire
// release through the messages this file's handlers take.
func TestOperatorMessagesMatchWireVectors(t *testing.T) {
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/TrueOpen/wire").Output()
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "testdata", "stakebook", "v1", "wallet_messages_amino_v1.json"))
	require.NoError(t, err)
	var doc struct {
		Cases []struct {
			Name    string `json:"name"`
			SignDoc string `json:"canonical_amino_json"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	amino := codec.NewLegacyAmino()
	amino.RegisterInterface((*sdk.Msg)(nil), nil)
	types.RegisterLegacyAminoCodec(amino)
	want := map[string]sdk.Msg{
		"delegate": &types.MsgDelegate{}, "undelegate": &types.MsgUndelegate{}, "redelegate": &types.MsgRedelegate{},
		"edit_commission": &types.MsgEditCommission{}, "set_auto_compound": &types.MsgSetAutoCompound{},
		"set_delegation_closed": &types.MsgSetDelegationClosed{},
	}
	seen := 0
	for _, vector := range doc.Cases {
		expected, ours := want[vector.Name]
		if !ours {
			continue
		}
		seen++
		var signed struct {
			Msgs []json.RawMessage `json:"msgs"`
		}
		require.NoError(t, json.Unmarshal([]byte(vector.SignDoc), &signed))
		require.Len(t, signed.Msgs, 1)
		var msg sdk.Msg
		require.NoError(t, amino.UnmarshalJSON(signed.Msgs[0], &msg), vector.Name)
		require.IsType(t, expected, msg)
		again, err := amino.MarshalJSON(msg)
		require.NoError(t, err)
		require.JSONEq(t, string(signed.Msgs[0]), string(again), vector.Name)
	}
	require.Equal(t, len(want), seen)
}
