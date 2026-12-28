package keeper

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/log"
	"cosmossdk.io/store"
	"cosmossdk.io/store/metrics"
	storetypes "cosmossdk.io/store/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/codec"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const testGenesisDay = uint64(20_000)

// ledgerBank keeps its balances in a store, so a rolled back branch rolls them
// back as well.
type ledgerBank struct {
	key      *storetypes.KVStoreKey
	disabled bool
	// refuse names receivers a payment to fails.
	refuse map[string]bool
}

func (b *ledgerBank) GetModuleAddress(name string) sdk.AccAddress { return address.Module(name)[:20] }
func (b *ledgerBank) GetHubParams(sdk.Context) hubtypes.HubParamsSnapshot {
	return hubtypes.HubParamsSnapshot{NativeTokenEnabled: !b.disabled}
}

func (b *ledgerBank) get(ctx context.Context, name string) uint64 {
	bz := sdk.UnwrapSDKContext(ctx).KVStore(b.key).Get([]byte(name))
	if bz == nil {
		return 0
	}
	return binary.BigEndian.Uint64(bz)
}

func (b *ledgerBank) set(ctx context.Context, name string, value uint64) {
	sdk.UnwrapSDKContext(ctx).KVStore(b.key).Set([]byte(name), binary.BigEndian.AppendUint64(nil, value))
}

func (b *ledgerBank) move(ctx context.Context, from, to string, amount uint64) error {
	if b.refuse[to] {
		return errors.New("refused")
	}
	balance := b.get(ctx, from)
	if amount > balance {
		return fmt.Errorf("%s holds %d, not %d", from, balance, amount)
	}
	b.set(ctx, from, balance-amount)
	b.set(ctx, to, b.get(ctx, to)+amount)
	return nil
}

func (b *ledgerBank) IssueNative(ctx context.Context, amount uint64) error {
	b.set(ctx, "supply", b.get(ctx, "supply")+amount)
	b.set(ctx, types.ModuleName, b.get(ctx, types.ModuleName)+amount)
	return nil
}
func (b *ledgerBank) NativeSupply(ctx context.Context) (uint64, error) {
	return b.get(ctx, "supply"), nil
}
func (b *ledgerBank) SendCoinsFromModuleToModule(ctx context.Context, from, to string, coins sdk.Coins) error {
	return b.move(ctx, from, to, coins.AmountOf(types.NativeDenom).Uint64())
}
func (b *ledgerBank) SendCoinsFromModuleToAccount(ctx context.Context, from string, to sdk.AccAddress, coins sdk.Coins) error {
	return b.move(ctx, from, to.String(), coins.AmountOf(types.NativeDenom).Uint64())
}
func (b *ledgerBank) NativeModuleBalance(ctx context.Context, name string) (uint64, error) {
	return b.get(ctx, name), nil
}
func (b *ledgerBank) LiquidityCustodyBalance(context.Context) (uint64, error) { return 3, nil }

type stakeInfo struct {
	validator       sdk.AccAddress
	cons            []byte
	self, delegated uint64
	commission      uint32
	joined          uint64
	below           bool
	shares          map[string]string
}

// ledgerStakes is the stakebook: bootstrap funds in the store, stakes fixed.
type ledgerStakes struct {
	bank        *ledgerBank
	validators  []*stakeInfo
	compoundBps uint64
	replaceErr  map[string]bool
	// replacedDays are the reward days bootstrap funds were replaced for.
	replacedDays []uint64
	snapshotErr  bool
	// badSnapshot names validators whose snapshot fails.
	badSnapshot map[string]bool
}

func (s *ledgerStakes) slot(holder sdk.AccAddress, role uint32) string {
	return fmt.Sprintf("bootstrap/%s/%d", holder, role)
}

func (s *ledgerStakes) ReplaceBootstrap(ctx context.Context, day uint64, source string, holder sdk.AccAddress, role uint32, amount uint64) (uint64, error) {
	if s.replaceErr[holder.String()] {
		return 0, errors.New("no stake book")
	}
	left := s.bank.get(ctx, s.slot(holder, role))
	used := min(left, amount)
	if used != 0 {
		s.replacedDays = append(s.replacedDays, day)
	}
	s.bank.set(ctx, s.slot(holder, role), left-used)
	return used, s.bank.move(ctx, source, "stake", used)
}

func (s *ledgerStakes) BootstrapOf(ctx context.Context, holder sdk.AccAddress, role uint32) (uint64, error) {
	return s.bank.get(ctx, s.slot(holder, role)), nil
}

func (s *ledgerStakes) CompoundReward(ctx context.Context, source string, holder sdk.AccAddress, _ uint32, amount uint64) (uint64, error) {
	if s.replaceErr[holder.String()] {
		return 0, errors.New("the bond takes no credit")
	}
	used := amount * s.compoundBps / 10_000
	return used, s.bank.move(ctx, source, "stake", used)
}

func (s *ledgerStakes) find(validator sdk.AccAddress) *stakeInfo {
	for _, info := range s.validators {
		if info.validator.Equals(validator) {
			return info
		}
	}
	return nil
}

func (s *ledgerStakes) RewardValidators(ctx context.Context) (list []sdk.AccAddress, err error) {
	today, _ := ledgerDay(ctx)
	for _, info := range s.validators {
		if !info.below && info.joined <= today {
			list = append(list, info.validator)
		}
	}
	return list, nil
}

func (s *ledgerStakes) RewardSigner(_ context.Context, cons []byte) (sdk.AccAddress, bool, error) {
	for _, info := range s.validators {
		if string(info.cons) == string(cons) {
			return info.validator, !info.below, nil
		}
	}
	return nil, false, nil
}

func (s *ledgerStakes) ValidatorDaySnapshot(_ context.Context, validator sdk.AccAddress) (uint64, uint64, string, uint32, error) {
	if s.snapshotErr {
		return 0, 0, "", 0, errors.New("no snapshot")
	}
	if s.badSnapshot[validator.String()] {
		return 0, 0, "", 0, errors.New("a broken book")
	}
	info := s.find(validator)
	return info.self, info.delegated, fmt.Sprint(info.delegated), info.commission, nil
}

func (s *ledgerStakes) ValidatorWeightedStake(_ context.Context, validator sdk.AccAddress) (uint64, error) {
	info := s.find(validator)
	return info.self + min(info.delegated, info.self*10), nil
}

func (s *ledgerStakes) SharesOn(_ context.Context, delegator, validator sdk.AccAddress, _ uint64) (string, error) {
	return s.find(validator).shares[delegator.String()], nil
}

func (s *ledgerStakes) DelegationStarts(_ context.Context, delegator sdk.AccAddress) (list []types.DelegationStart, err error) {
	for _, info := range s.validators {
		if info.shares[delegator.String()] != "" {
			list = append(list, types.DelegationStart{Validator: info.validator, FirstDay: max(info.joined, testGenesisDay)})
		}
	}
	return list, nil
}

type ledgerFixture struct {
	// nodeBond is the bond every node is read with, none for zero.
	nodeBond uint64
	t        testing.TB
	k        Keeper
	ctx      sdk.Context
	bank     *ledgerBank
	stakes   *ledgerStakes
	gate     modelGateFunc
	// last is the state of the block that ran last, with its events.
	last sdk.Context
	// unread leaves out the read of the pool that stands behind every order.
	unread bool
	// step is how many heights a block moves on; zero is one.
	step int64
	// broken names the days that cannot be settled for now.
	broken func(day uint64) bool
	// store is the store of the module, for a test that damages a row.
	store storetypes.StoreKey
}

func who(b byte) sdk.AccAddress {
	raw := make([]byte, 20)
	raw[0], raw[19] = b, 1
	return raw
}

func testModel(b byte) []byte {
	raw := make([]byte, 32)
	raw[0] = b
	return raw
}

func countAll(_ context.Context, row *types.DayModelFlow, flow uint64) (uint64, error) {
	row.Outcome = types.ModelDayOutcome_MODEL_DAY_OUTCOME_COUNTED
	return flow, nil
}

func ledgerGenesis() *types.GenesisState {
	gs := types.DefaultGenesis()
	gs.Params.RewardFlowBpsOfBond = 100_000
	gs.Bucket = types.BucketState{
		Water: shared.NewAmount(0), SupplySideStandard: shared.NewAmount(13_440_000 * types.UTO1PerTO1),
		BuilderSideStandard: shared.NewAmount(3_780_000 * types.UTO1PerTO1), ValidatorFloor: shared.NewAmount(300_000 * types.UTO1PerTO1),
		Day: testGenesisDay - 1, GenesisDay: testGenesisDay,
	}
	for i, category := range []types.BuilderCategory{
		types.BuilderCategory_BUILDER_CATEGORY_TEAM, types.BuilderCategory_BUILDER_CATEGORY_INVESTOR, types.BuilderCategory_BUILDER_CATEGORY_FOUNDATION,
	} {
		gs.BuilderPayees = append(gs.BuilderPayees, types.BuilderPayee{Category: category, PayeeAddress: who(byte(200 + i)).String()})
	}
	for b := byte(1); b <= 3; b++ {
		gs.Whitelist = append(gs.Whitelist, types.WhitelistEntry{
			ModelId: testModel(b), ProfileVersion: 1, StandardSpecHash: testModel(b), MinPoolStake: shared.NewAmount(1), MinEntities: 1,
			CapMultiplierBps: 20_000, Status: types.WhitelistStatus_WHITELIST_STATUS_ACTIVE, ReferenceUnitPrice: shared.NewAmount(1), ReferenceQuantity: 1,
		})
	}
	return gs
}

// newStore returns a keeper without state.
func newStore(t testing.TB) *ledgerFixture {
	key, bankKey := storetypes.NewKVStoreKey(types.StoreKey), storetypes.NewKVStoreKey("test_bank")
	// A plain database store: the unsaved part of an IAVL tree is sorted again
	// for every iterator, which makes long runs quadratic. Such a store has no
	// prefix, so each needs its own database.
	db := dbm.NewMemDB()
	stores := store.NewCommitMultiStore(db, log.NewNopLogger(), metrics.NewNoOpMetrics())
	stores.MountStoreWithDB(key, storetypes.StoreTypeDB, db)
	stores.MountStoreWithDB(bankKey, storetypes.StoreTypeDB, dbm.NewMemDB())
	require.NoError(t, stores.LoadLatestVersion())
	ctx := sdk.NewContext(stores, cmtproto.Header{}, false, log.NewNopLogger())
	bank := &ledgerBank{key: bankKey, refuse: map[string]bool{}}
	stakes := &ledgerStakes{bank: bank, replaceErr: map[string]bool{}, badSnapshot: map[string]bool{}}
	k := NewKeeper(runtime.NewKVStoreService(key), codec.NewProtoCodec(codectypes.NewInterfaceRegistry()),
		addresscodec.NewBech32Codec(sdk.GetConfig().GetBech32AccountAddrPrefix()), address.Module("gov")[:20], bank, bank, bank, stakes)
	return &ledgerFixture{t: t, k: k, ctx: ctx, bank: bank, stakes: stakes, gate: countAll, store: key}
}

func newLedger(t testing.TB) *ledgerFixture {
	f := newStore(t)
	require.NoError(t, f.k.InitGenesis(f.ctx, *ledgerGenesis()))
	return f
}

func (f *ledgerFixture) addValidator(b byte, self, delegated uint64, commission uint32) *stakeInfo {
	info := &stakeInfo{
		validator: who(b), cons: []byte{b}, self: self, delegated: delegated, commission: commission, joined: testGenesisDay, shares: map[string]string{},
	}
	f.stakes.validators = append(f.stakes.validators, info)
	return info
}

func (f *ledgerFixture) at(day, second uint64) sdk.Context {
	height := f.ctx.BlockHeight() + max(f.step, 1)
	f.ctx = f.ctx.WithBlockHeight(height)
	return f.ctx.WithBlockTime(time.Unix(int64(day*secondsPerDay+second), 0).UTC()).WithEventManager(sdk.NewEventManager())
}

// block runs one block, signed by every validator, and checks the books.
func (f *ledgerFixture) block(day uint64) sdk.Context {
	var signers []*stakeInfo
	signers = append(signers, f.stakes.validators...)
	return f.blockSignedBy(day, signers...)
}

func (f *ledgerFixture) blockSignedBy(day uint64, signers ...*stakeInfo) sdk.Context {
	f.t.Helper()
	var votes []abci.VoteInfo
	for _, info := range signers {
		votes = append(votes, abci.VoteInfo{Validator: abci.Validator{Address: info.cons, Power: 1}, BlockIdFlag: cmtproto.BlockIDFlagCommit})
	}
	ctx := f.at(day, uint64(f.ctx.BlockHeight())%secondsPerDay).WithVoteInfos(votes)
	f.keepRunning(ctx)
	require.NoError(f.t, f.k.advanceDays(ctx, func(ctx context.Context, row *types.DayModelFlow, flow uint64) (uint64, error) {
		if f.broken != nil && f.broken(row.Day) {
			return 0, errors.New("the day is broken")
		}
		return f.gate(ctx, row, flow)
	}))
	require.NoError(f.t, f.k.processRewards(ctx))
	f.last = ctx
	return ctx
}

// keepRunning stands for the blocks between two blocks of a test on the same or
// the next day. A larger step is a halt.
func (f *ledgerFixture) keepRunning(ctx sdk.Context) {
	last, err := optional(ctx, f.k.LastBlockTime)
	require.NoError(f.t, err)
	now := uint64(ctx.BlockTime().Unix())
	if last != nil && now/secondsPerDay <= *last/secondsPerDay+1 {
		require.NoError(f.t, f.k.LastBlockTime.Set(ctx, now-1))
	}
}

func (f *ledgerFixture) order(model, gateway, worker byte, amount uint64, checkers ...types.CheckerFee) types.OrderFlow {
	day, _ := ledgerDay(f.last)
	return types.OrderFlow{
		Day: day, ModelID: testModel(model), ProfileVersion: 1, Payer: who(250), Gateway: who(gateway), Worker: who(worker),
		ComputeAmount: amount, InferenceFee: amount - amount/50, CheckerFees: checkers, Basis: types.DispatchBasisDrawn,
	}
}

func (f *ledgerFixture) send(flow types.OrderFlow) {
	f.t.Helper()
	require.NoError(f.t, f.k.OnOrderFinal(f.last, flow))
	if !f.unread {
		// The node is alone in the pool, so no limit applies.
		key := modelKey(flow.ModelID, flow.ProfileVersion)
		require.NoError(f.t, f.k.ShareTotals.Set(f.last, collections.Join(flow.Day, key), 1))
		require.NoError(f.t, f.k.WorkerShares.Set(f.last, collections.Join3(flow.Day, key, flow.Worker.String()), types.ShareDenominator))
		if f.nodeBond != 0 {
			require.NoError(f.t, f.k.WorkerBonds.Set(f.last, collections.Join(flow.Day, flow.Worker.String()), f.nodeBond))
		}
	}
}

func (f *ledgerFixture) cash(amount uint64) {
	f.t.Helper()
	f.bank.set(f.last, "supply", f.bank.get(f.last, "supply")+amount)
	ledger, err := f.k.MintLedger.Get(f.last)
	require.NoError(f.t, err)
	require.NoError(f.t, addToAmount(&ledger.GenesisMinted, amount))
	require.NoError(f.t, f.k.MintLedger.Set(f.last, ledger))
	f.bank.set(f.last, types.ValidatorCashModuleName, f.bank.get(f.last, types.ValidatorCashModuleName)+amount)
	require.NoError(f.t, f.k.CreditValidatorCash(f.last, amount))
}

func (f *ledgerFixture) record(day uint64) types.DayRecord {
	f.t.Helper()
	record, err := f.k.DayRecords.Get(f.ctx, day)
	require.NoError(f.t, err)
	return record
}

func (f *ledgerFixture) claim(holder sdk.AccAddress, days uint32) *types.MsgClaimRewardsResponse {
	f.t.Helper()
	response, err := NewMsgServerImpl(f.k).ClaimRewards(f.last, &types.MsgClaimRewards{ClaimerAddress: holder.String(), MaxDays: days})
	require.NoError(f.t, err)
	return response
}

func units(t testing.TB, amount shared.Amount) uint64 {
	t.Helper()
	value, err := shared.ParseAmount(amount)
	require.NoError(t, err)
	return value
}

func sum(t testing.TB, amounts ...shared.Amount) (total uint64) {
	t.Helper()
	for _, amount := range amounts {
		total += units(t, amount)
	}
	return total
}

// failures returns the reasons of the failure events of the last block.
func (f *ledgerFixture) failures() (reasons []string) {
	for _, event := range f.last.EventManager().Events() {
		if strings.HasSuffix(event.Type, "EventDaySettlementFailed") || strings.HasSuffix(event.Type, "EventLedgerStepFailed") {
			text := ""
			for _, name := range []string{"step", "payee_address", "reason"} {
				if value, ok := event.GetAttribute(name); ok {
					text += value.Value
				}
			}
			reasons = append(reasons, text)
		}
	}
	return reasons
}

// checkBooks proves that every coin in the module accounts is owed to somebody,
// that no closed day created or lost any, and that the caps hold.
func (f *ledgerFixture) checkBooks() {
	t, ctx, k := f.t, f.last, f.k
	t.Helper()
	ledger, err := k.MintLedger.Get(ctx)
	require.NoError(t, err)
	totals, err := ledger.Totals()
	require.NoError(t, err)
	require.Equal(t, totals.Total(), f.bank.get(ctx, "supply"))
	vault, err := k.OverflowVault.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, units(t, vault.Balance), f.bank.get(ctx, types.OverflowVaultModuleName))

	owed, minted, sealed := uint64(0), uint64(0), uint64(0)
	carried, kept := uint64(0), uint64(0)
	cursor, err := optional(ctx, k.RemainderCursor)
	require.NoError(t, err)
	expired, err := k.sweepState(ctx, expirySweep)
	require.NoError(t, err)
	require.NoError(t, k.DayRecords.Walk(ctx, nil, func(day uint64, record types.DayRecord) (bool, error) {
		if record.Status == types.DayStatus_DAY_STATUS_OPEN {
			return false, nil
		}
		// The remainder of a day is kept until the day that takes it is minted.
		if record.Status == types.DayStatus_DAY_STATUS_MATURED {
			kept = 0
		}
		owed, kept = owed+kept, 0
		if awaitsSettlement(record) {
			require.Equal(t, sum(t, record.WaterBefore, record.SupplySideStandard), sum(t, record.SetAside.Reserved, record.Overflow, record.WaterAfter))
			require.Zero(t, sum(t, record.Pay, record.ValidatorTopUp))
			carried = 0
			return false, nil
		}
		returned := uint64(0)
		if record.SetAside != nil {
			returned = units(t, record.SetAside.Returned)
		}
		require.Equal(t, sum(t, record.WaterBefore, record.SupplySideStandard), returned+sum(t, record.Pay, record.ValidatorTopUp, record.Overflow, record.WaterAfter))
		require.Equal(t, sum(t, record.Pay)+carried, sum(t, record.GpuAmount, record.ValidatorAmount, record.GatewayAmount))
		summed := (cursor == nil || cursor.Day != day) && record.Status != types.DayStatus_DAY_STATUS_SET_ASIDE
		if summed && day >= expired.Day && (day > expired.Day || expired.LastPayeeAddress == "") {
			// given out + left over = the pools of the day
			_, unowned, err := k.dayPools(ctx, record)
			require.NoError(t, err)
			given := uint64(0)
			require.NoError(t, k.DayPayees.Walk(ctx, collections.NewPrefixedTripleRange[uint64, string, uint32](day), func(key collections.Triple[uint64, string, uint32]) (bool, error) {
				earned, err := k.earnedReward(ctx, day, key.K2(), types.RewardRole(key.K3()))
				require.NoError(t, err)
				given += earned.amount + earned.forfeited
				return false, nil
			}))
			rows, err := k.validatorDayRows(ctx, day)
			require.NoError(t, err)
			for _, row := range rows {
				given += units(t, row.DelegatorMinted)
			}
			require.Equal(t, sum(t, record.Pay, record.ValidatorTopUp)+carried, given+unowned+units(t, record.RemainderCarried), "day %d", day)
		}
		if record.Status == types.DayStatus_DAY_STATUS_MATURED {
			minted += sum(t, record.Pay, record.ValidatorTopUp, record.Overflow)
			sealed += sum(t, record.TeamAmount, record.InvestorAmount, record.FoundationAmount, record.OverflowBuilderAmount)
			kept = units(t, record.RemainderCarried)
		}
		carried = units(t, record.RemainderCarried)
		if record.SetAside != nil {
			carried, kept = 0, 0 // it went to the vault
		}
		return false, nil
	}))
	owed += kept
	require.Equal(t, minted, totals.SupplySide)
	require.Equal(t, sealed, totals.BuilderSide)

	require.NoError(t, k.DayPayees.Walk(ctx, nil, func(key collections.Triple[uint64, string, uint32]) (bool, error) {
		record, err := k.DayRecords.Get(ctx, key.K1())
		require.NoError(t, err)
		if record.Status != types.DayStatus_DAY_STATUS_MATURED {
			return false, nil
		}
		role := types.RewardRole(key.K3())
		row, err := k.RewardBalances.Get(ctx, collections.Join3(key.K1(), key.K2(), key.K3()))
		if errors.Is(err, collections.ErrNotFound) || row.ExpiredAmount != zeroAmount {
			earned, err := k.earnedReward(ctx, key.K1(), key.K2(), role)
			require.NoError(t, err)
			owed += earned.amount + earned.forfeited
			return false, nil
		}
		require.NoError(t, err)
		left, err := rewardLeft(row)
		require.NoError(t, err)
		owed += left
		return false, nil
	}))
	pool, err := k.ValidatorCashPool.Get(ctx)
	require.NoError(t, err)
	cash := units(t, pool.Balance)
	require.NoError(t, k.ValidatorDayRewards.Walk(ctx, nil, func(key collections.Pair[uint64, string], row types.ValidatorDayReward) (bool, error) {
		cash += units(t, row.DelegatorCash) - units(t, row.DelegatorCashClaimed)
		record, err := k.DayRecords.Get(ctx, key.K1())
		require.NoError(t, err)
		if record.Status == types.DayStatus_DAY_STATUS_MATURED {
			owed += units(t, row.DelegatorMinted) - units(t, row.DelegatorMintedClaimed)
		}
		return false, nil
	}))
	require.NoError(t, k.ValidatorCashBalances.Walk(ctx, nil, func(_ string, row types.ValidatorCashBalance) (bool, error) {
		cash += units(t, row.Amount)
		return false, nil
	}))
	require.Equal(t, owed, f.bank.get(ctx, types.ModuleName), "the emission account holds what is owed")
	require.Equal(t, cash, f.bank.get(ctx, types.ValidatorCashModuleName), "the cash account holds what is owed")
}
