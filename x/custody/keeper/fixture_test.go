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
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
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
	remintAmount    = uint64(33)
)

// startTime is midnight UTC, so that a test can place itself in the day.
var startTime = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

func addressOf(b byte) string { return sdk.AccAddress(bytes.Repeat([]byte{b}, 20)).String() }

func sorted(addresses ...string) []string {
	slices.Sort(addresses)
	return addresses
}

// host stands in for x/bank, x/hub and x/timelock. Its
// balances are in the store, so that a cache context drops them like the real
// bank does.
type host struct {
	key       storetypes.StoreKey
	accounts  map[string]bool
	blocked   string
	restrict  banktypes.SendRestrictionFn
	calls     []string
	refuse    error
	panicking bool
	panicsFor string // the recipient a transfer to whom panics
	emergency uint64 // the emergency upgrade that is open
	waits     bool   // a mint is above the limit of the day
	version   uint64 // of the issuance limits, 1 when not set
	paused    bool
	reviewed  string // the Worker of settlement case 3 and conviction case 4
	pruned    bool   // both cases are gone
	service   string // its service address
}

func (h *host) GetHubParams(sdk.Context) hubtypes.HubParamsSnapshot {
	return hubtypes.HubParamsSnapshot{BusinessDenom: hubtypes.DefaultBusinessDenom}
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
	if to.String() == h.panicsFor {
		panic("broken module")
	}
	amount := coins.AmountOf(hubtypes.DefaultBusinessDenom).Uint64()
	balance := h.GetBalance(ctx, from, hubtypes.DefaultBusinessDenom).Amount.Uint64()
	if balance < amount {
		return sdkerrors.ErrInsufficientFunds.Wrapf("%d is smaller than %d", balance, amount)
	}
	h.set(ctx, from, balance-amount)
	h.set(ctx, to, h.GetBalance(ctx, to, hubtypes.DefaultBusinessDenom).Amount.Uint64()+amount)
	return nil
}

func (h *host) call(format string, args ...any) error {
	h.calls = append(h.calls, fmt.Sprintf(format, args...))
	if h.panicking {
		panic("broken module")
	}
	return h.refuse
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

func (h *host) ResolveSettlementReviewFor(_ context.Context, authority string, review types.CustodyResolveSettlementReview) error {
	return h.call("settle %s %v", authority, review)
}

func (h *host) ResolveConvictionReviewFor(_ context.Context, authority string, review types.CustodyResolveConvictionReview) error {
	return h.call("convict %s %v", authority, review)
}

func (h *host) DismissFreezeCauseFor(_ context.Context, authority string, cause types.CustodyDismissFreezeCause) error {
	return h.call("dismiss %s %v", authority, cause)
}

func (h *host) SettlementCaseWorker(_ context.Context, id uint64) (string, error) {
	return h.caseWorker(id, 3)
}

func (h *host) ConvictionCaseWorker(_ context.Context, id uint64) (string, error) {
	return h.caseWorker(id, 4)
}

func (h *host) caseWorker(id, known uint64) (string, error) {
	if h.pruned || id != known {
		return "", types.ErrNotFound
	}
	return h.reviewed, nil
}

func (h *host) IsWorkerSigner(_ context.Context, worker, address string) (bool, error) {
	return address == worker || worker == h.reviewed && address == h.service, nil
}

// issuanceLimits are the limits in force, of version 1.
var issuanceLimits = issuancetypes.IssuanceParamsV1{
	SchemaVersion: issuancetypes.ParamsSchemaVersionV1,
	MintLimit:     shared.NewAmount(10), DailyMintLimit: shared.NewAmount(20), MinBurnAmount: shared.NewAmount(3),
}

func (h *host) checkOpen() error {
	if h.paused {
		return issuancetypes.ErrPaused
	}
	return nil
}

func (h *host) CheckMint(context.Context, string, uint64, string) error {
	if h.waits {
		return issuancetypes.ErrDailyLimit
	}
	return h.checkOpen()
}

func (h *host) CheckRemint(context.Context, uint64) (uint64, error) {
	return remintAmount, h.checkOpen()
}

func (h *host) CheckResume(context.Context) error {
	if !h.paused {
		return issuancetypes.ErrNotPaused
	}
	return nil
}

func (h *host) CheckParams(_ context.Context, version uint64, _ issuancetypes.IssuanceParamsV1) error {
	if version != max(h.version, 1) {
		return issuancetypes.ErrParamsVersion
	}
	return nil
}

func (h *host) TightensParams(_ context.Context, params issuancetypes.IssuanceParamsV1) (bool, error) {
	return issuanceLimits.Tightens(params)
}

func (h *host) MintFor(_ context.Context, proposal uint64, recipient string, amount uint64, deposit string) error {
	return h.call("mint %d %s %d %s", proposal, recipient, amount, deposit)
}

func (h *host) RemintFor(_ context.Context, proposal, burn uint64) (string, uint64, error) {
	return addressOf(0x70), remintAmount, h.call("remint %d %d", proposal, burn)
}

func (h *host) ResumeFor(_ context.Context, proposal uint64, reason string) error {
	h.paused = false
	return h.call("resume %d %s", proposal, reason)
}

func (h *host) SetParamsFor(_ context.Context, proposal, version uint64, params issuancetypes.IssuanceParamsV1) error {
	return h.call("params %d %d %s %s %s", proposal, version, params.MintLimit.AtomicUnits, params.DailyMintLimit.AtomicUnits, params.MinBurnAmount.AtomicUnits)
}

func (h *host) PauseFor(_ context.Context, member, reason string) (bool, error) {
	changed := !h.paused
	h.paused = true
	return changed, h.call("pause %s %s", member, reason)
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

var allActions = []types.CustodyActionKind{1, 9, 10, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22}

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
	h := &host{key: bankKey, accounts: map[string]bool{}, emergency: 7, reviewed: addressOf(0x80), service: addressOf(0x81)}
	k := NewKeeper(runtime.NewKVStoreService(key), codec.NewProtoCodec(codectypes.NewInterfaceRegistry()), addresscodec.NewBech32Codec("trueopen"),
		Dependencies{Account: h, Bank: h, Hub: h, Timelock: h, Issuance: h})
	h.restrict = k.BookTransfer
	k.SetPenaltyReviewer(h)
	k.SetWorkerReviewer(h)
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
	return f.host.GetBalance(f.ctx, parsed, hubtypes.DefaultBusinessDenom).Amount.Uint64()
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
