package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/codec"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

func init() {
	sdk.GetConfig().SetBech32PrefixForAccount("trueopen", "trueopenpub")
}

const (
	open      = types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_OPEN
	waiting   = types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_WAITING
	executed  = types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED
	cancelled = types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_CANCELLED
	expired   = types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXPIRED
	voided    = types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_VOIDED
	failed    = types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_FAILED

	delaySeconds    = types.MinDelaySeconds
	lifetimeSeconds = uint64(14 * 24 * 60 * 60)
	dailyLimit      = uint64(1_000)
	hotLimit        = uint64(100)
	startBalance    = uint64(1_000_000)
)

// startTime is midnight UTC, so that a test can place itself in the day.
var startTime = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

func addressOf(b byte) string { return sdk.AccAddress(bytes.Repeat([]byte{b}, 20)).String() }

func sorted(addresses ...string) []string {
	slices.Sort(addresses)
	return addresses
}

// host stands in for x/bank, x/hub, x/emission, x/stakebook and x/timelock. Its
// balances are in the store, so that a cache context drops them like the real
// bank does.
type host struct {
	key       storetypes.StoreKey
	enabled   bool
	accounts  map[string]bool
	blocked   string
	restrict  banktypes.SendRestrictionFn
	calls     []string
	refuse    error
	panicking bool
	vested    uint64
	slot      uint64 // what the only bootstrap slot holds
	inUse     uint64 // the part of it that a recall leaves for now
	emergency uint64 // the emergency upgrade that is open
}

func (h *host) GetHubParams(sdk.Context) hubtypes.HubParamsSnapshot {
	return hubtypes.HubParamsSnapshot{NativeTokenEnabled: h.enabled}
}

func (h *host) BlockedAddr(address sdk.AccAddress) bool { return address.String() == h.blocked }

func (h *host) GetBalance(ctx context.Context, address sdk.AccAddress, denom string) sdk.Coin {
	raw := sdk.UnwrapSDKContext(ctx).KVStore(h.key).Get(address)
	return sdk.NewCoin(denom, sdkmath.NewIntFromUint64(sdk.BigEndianToUint64(raw)))
}

func (h *host) set(ctx context.Context, address sdk.AccAddress, amount uint64) {
	sdk.UnwrapSDKContext(ctx).KVStore(h.key).Set(address, sdk.Uint64ToBigEndian(amount))
}

func (h *host) SendCoins(ctx context.Context, from, to sdk.AccAddress, coins sdk.Coins) error {
	to, err := h.restrict(ctx, from, to, coins)
	if err != nil {
		return err
	}
	amount := coins.AmountOf(shared.NativeDenom).Uint64()
	balance := h.GetBalance(ctx, from, shared.NativeDenom).Amount.Uint64()
	if balance < amount {
		return sdkerrors.ErrInsufficientFunds.Wrapf("%d is smaller than %d", balance, amount)
	}
	h.set(ctx, from, balance-amount)
	h.set(ctx, to, h.GetBalance(ctx, to, shared.NativeDenom).Amount.Uint64()+amount)
	return nil
}

func (h *host) call(format string, args ...any) error {
	h.calls = append(h.calls, fmt.Sprintf(format, args...))
	if h.panicking {
		panic("broken module")
	}
	return h.refuse
}

func (h *host) AllocateBootstrapFor(_ context.Context, operator, holder sdk.AccAddress, role uint32, amount, day uint64, cards uint32) error {
	return h.call("allocate %s %s %d %d %d %d", operator, holder, role, amount, day, cards)
}

func (h *host) RecallBootstrapFor(_ context.Context, operator, holder sdk.AccAddress, role uint32, amount uint64) error {
	if err := h.call("recall %s %s %d %d", operator, holder, role, amount); err != nil {
		return err
	}
	h.slot = max(h.slot-amount, min(h.slot, h.inUse))
	return nil
}

func (h *host) BootstrapOf(context.Context, sdk.AccAddress, uint32) (uint64, error) {
	return h.slot, nil
}

func (h *host) ClaimVestedFor(_ context.Context, beneficiary sdk.AccAddress, grant uint64) (uint64, error) {
	return h.vested, h.call("claim %s %d", beneficiary, grant)
}

func (h *host) ProposeBeneficiaryFor(_ context.Context, beneficiary sdk.AccAddress, grant uint64, next sdk.AccAddress) error {
	return h.call("propose beneficiary %s %d %s", beneficiary, grant, next)
}

func (h *host) AcceptBeneficiaryFor(_ context.Context, next sdk.AccAddress, grant uint64) error {
	return h.call("accept beneficiary %s %d", next, grant)
}

func (h *host) ProposeBuilderPayeeFor(_ context.Context, payee sdk.AccAddress, category emissiontypes.BuilderCategory, next sdk.AccAddress) error {
	return h.call("propose payee %s %d %s", payee, category, next)
}

func (h *host) AcceptBuilderPayeeFor(_ context.Context, next sdk.AccAddress, category emissiontypes.BuilderCategory) error {
	return h.call("accept payee %s %d", next, category)
}

func (h *host) CancelTimelockedFor(_ context.Context, canceller string, operation uint64, reason string) error {
	return h.call("cancel %s %d %s", canceller, operation, reason)
}

func (h *host) ProposeEmergencyFor(_ context.Context, foundation string, content timelocktypes.EmergencyUpgradeContentV1) error {
	return h.call("propose emergency %s %v", foundation, content)
}

func (h *host) WithdrawEmergencyFor(_ context.Context, foundation string, id uint64, reason string) error {
	return h.call("withdraw emergency %s %d %s", foundation, id, reason)
}

func (h *host) VetoEmergencyFor(_ context.Context, canceller string, id uint64, reason string) error {
	return h.call("veto emergency %s %d %s", canceller, id, reason)
}

func (h *host) CheckEmergencyOpen(_ context.Context, id uint64) error {
	if id != h.emergency {
		return errRefused
	}
	return nil
}

func (h *host) AcceptCancellerFor(_ context.Context, address string) error {
	return h.call("accept canceller %s", address)
}

func (h *host) ReviewPenaltiesFor(_ context.Context, authority string, review types.CustodyReviewPenalties) error {
	return h.call("review %s %d %d %v %s", authority, review.PenaltyKind, review.Decision, review.PenaltyIds, review.Reason)
}

func (h *host) HasAccount(_ context.Context, address sdk.AccAddress) bool {
	return h.accounts[address.String()]
}

func (h *host) NewAccountWithAddress(_ context.Context, address sdk.AccAddress) sdk.AccountI {
	return authtypes.NewBaseAccountWithAddress(address)
}

func (h *host) SetAccount(_ context.Context, account sdk.AccountI) {
	h.accounts[account.GetAddress().String()] = true
}

type fixture struct {
	t       *testing.T
	ctx     sdk.Context
	k       Keeper
	msg     types.MsgServer
	query   types.QueryServer
	host    *host
	key     storetypes.StoreKey
	members []string
	self    sdk.AccAddress
	to      string
	hot     string
}

var allActions = []types.CustodyActionKind{1, 2, 3, 4, 5, 8, 9, 10, 11, 12, 13, 14, 15}

// newFixture has account 1, controlled by 3 of 5, holding startBalance.
func newFixture(t *testing.T, mutate ...func(*types.Custody)) *fixture {
	t.Helper()
	f := emptyFixture(t)
	custody := types.Custody{
		Id: 1, Address: f.self.String(), Name: "foundation", MemberAddresses: f.members, Threshold: 3, MemberVersion: 1,
		Limits: types.CustodyLimits{
			DailyLimit: shared.NewAmount(dailyLimit), DelaySeconds: delaySeconds, ProposalLifetimeSeconds: lifetimeSeconds,
			HotOperatorAddress: f.hot, HotDailyLimit: shared.NewAmount(hotLimit), HotDestinationAddresses: []string{f.to},
		},
		AllowedActions: allActions,
	}
	for _, change := range mutate {
		change(&custody)
	}
	gs := types.DefaultGenesis()
	gs.Custodies = []types.Custody{custody}
	gs.Totals = []types.CustodyTotals{{CustodyId: 1, Received: shared.NewAmount(startBalance), Paid: shared.NewAmount(0)}}
	require.NoError(t, f.k.InitGenesis(f.ctx, *gs))
	f.host.set(f.ctx, f.self, startBalance)
	return f
}

func emptyFixture(t *testing.T) *fixture {
	t.Helper()
	key, bankKey := storetypes.NewKVStoreKey(types.StoreKey), storetypes.NewKVStoreKey("fakebank")
	ctx := testutil.DefaultContextWithKeys(
		map[string]*storetypes.KVStoreKey{types.StoreKey: key, "fakebank": bankKey}, nil, nil,
	).WithBlockTime(startTime).WithBlockHeight(10).WithChainID("trueopen-test-1").WithEventManager(sdk.NewEventManager())
	h := &host{key: bankKey, enabled: true, accounts: map[string]bool{}, slot: 1_000, emergency: 7}
	k := NewKeeper(runtime.NewKVStoreService(key), codec.NewProtoCodec(codectypes.NewInterfaceRegistry()), addresscodec.NewBech32Codec("trueopen"),
		Dependencies{Account: h, Bank: h, Hub: h, Emission: h, Stakebook: h, BuilderPayee: h, Timelock: h})
	h.restrict = k.BookTransfer
	k.SetPenaltyReviewer(h)
	return &fixture{
		t: t, ctx: ctx, k: k, msg: NewMsgServerImpl(k), query: NewQueryServerImpl(k), host: h, key: key,
		members: sorted(addressOf(1), addressOf(2), addressOf(3), addressOf(4), addressOf(5)),
		self:    types.CustodyAddress(1), to: addressOf(0x70), hot: addressOf(0x71),
	}
}

func (f *fixture) at(seconds uint64) {
	f.ctx = f.ctx.WithBlockTime(startTime.Add(time.Duration(seconds) * time.Second))
}

func (f *fixture) endBlock() {
	f.t.Helper()
	require.NoError(f.t, f.k.EndBlocker(f.ctx))
}

// transfer proposes as member and returns the proposal.
func (f *fixture) transfer(member int, amount uint64) types.CustodyProposal {
	f.t.Helper()
	response, err := f.msg.CustodyTransfer(f.ctx, &types.MsgCustodyTransfer{
		MemberAddress: f.members[member], CustodyId: 1, RecipientAddress: f.to, Amount: shared.NewAmount(amount),
	})
	require.NoError(f.t, err)
	p := f.get(response.ProposalId)
	require.Equal(f.t, response.Status, p.Status)
	return p
}

func (f *fixture) get(id uint64) types.CustodyProposal {
	f.t.Helper()
	p, err := f.k.proposal(f.ctx, id)
	require.NoError(f.t, err)
	return p
}

func (f *fixture) approve(member string, p types.CustodyProposal) (*types.MsgCustodyApproveResponse, error) {
	return f.msg.CustodyApprove(f.ctx, &types.MsgCustodyApprove{MemberAddress: member, ProposalId: p.Id, CustodyId: p.CustodyId, ActionHash: p.ActionHash})
}

// pass adds the approvals of the next members until the threshold of 3.
func (f *fixture) pass(p types.CustodyProposal) types.CustodyProposal {
	f.t.Helper()
	for _, member := range f.members {
		if f.get(p.Id).Status != open {
			break
		}
		_, err := f.approve(member, p)
		require.NoError(f.t, err)
	}
	return f.get(p.Id)
}

func (f *fixture) cancel(member string, id uint64) (types.CustodyProposalStatus, error) {
	response, err := f.msg.CustodyCancel(f.ctx, &types.MsgCustodyCancel{MemberAddress: member, ProposalId: id})
	if err != nil {
		return 0, err
	}
	return response.Status, nil
}

func (f *fixture) balance(address string) uint64 {
	f.t.Helper()
	parsed, err := sdk.AccAddressFromBech32(address)
	require.NoError(f.t, err)
	return f.host.GetBalance(f.ctx, parsed, shared.NativeDenom).Amount.Uint64()
}

func (f *fixture) custody() types.Custody {
	f.t.Helper()
	custody, err := f.k.Custodies.Get(f.ctx, 1)
	require.NoError(f.t, err)
	return custody
}

func (f *fixture) setMembers(member int, threshold uint32, members ...string) types.CustodyProposal {
	f.t.Helper()
	response, err := f.msg.CustodySetMembers(f.ctx, &types.MsgCustodySetMembers{
		MemberAddress: f.members[member], CustodyId: 1, MemberAddresses: sorted(members...), Threshold: threshold,
	})
	require.NoError(f.t, err)
	return f.get(response.ProposalId)
}

// dump is every row of the custody store.
func dump(ctx sdk.Context, key storetypes.StoreKey) map[string]string {
	rows := map[string]string{}
	iterator := ctx.KVStore(key).Iterator(nil, nil)
	defer func() { _ = iterator.Close() }()
	for ; iterator.Valid(); iterator.Next() {
		rows[string(iterator.Key())] = string(iterator.Value())
	}
	return rows
}

var errRefused = errors.New("refused")
