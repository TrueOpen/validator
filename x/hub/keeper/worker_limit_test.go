package keeper_test

import (
	"context"
	"math"
	"testing"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/hub/keeper"
	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// fixedPeriods numbers settlement periods of one length, 0 for none.
type fixedPeriods uint64

func (p fixedPeriods) SettlementPeriodStarts(_ context.Context, _, from, to uint64) ([]types.SettlementPeriodStart, error) {
	if p == 0 {
		return []types.SettlementPeriodStart{{Height: from, Unset: true}}, nil
	}
	starts := []types.SettlementPeriodStart{{Height: from, Period: from / uint64(p)}}
	for period := from/uint64(p) + 1; period*uint64(p) <= to; period++ {
		starts = append(starts, types.SettlementPeriodStart{Height: period * uint64(p), Period: period})
	}
	return starts, nil
}

// switchedPeriods has no period before height on and periods of 100 blocks after.
type switchedPeriods struct{ on uint64 }

func (p switchedPeriods) SettlementPeriodStarts(ctx context.Context, since, from, to uint64) ([]types.SettlementPeriodStart, error) {
	var starts []types.SettlementPeriodStart
	if from < p.on {
		starts = append(starts, types.SettlementPeriodStart{Height: from, Unset: true})
	}
	if to < p.on {
		return starts, nil
	}
	rest, err := fixedPeriods(100).SettlementPeriodStarts(ctx, since, max(from, p.on), to)
	if len(starts) > 0 {
		rest[0].Changed = true
	}
	return append(starts, rest...), err
}

const (
	limitStart    = uint64(300)
	limitBond     = uint64(1_000_000)
	limitLent     = uint64(400_000)
	limitQuotaBps = uint32(5_000)
)

type limitFixture struct {
	*fixture
	hooks    *econHooks
	server   types.MsgServer
	operator string
	account  sdk.AccAddress
}

// newLimitFixture has one node with a bond and bootstrap funds, half of which is its
// order quota per 100 blocks, and keeps the history from limitStart on.
func newLimitFixture(t *testing.T, start uint64) *limitFixture {
	t.Helper()
	f, hooks := econFixture(t)
	f.keeper.SetSettlementPeriods(fixedPeriods(100))
	operator := econNode(t, f, 0x51, limitBond)
	hooks.set(operator, limitLent)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Service.WorkerQuotaPeriodValueBpsOfBond = limitQuotaBps
	params.WorkerLimitHistoryStartHeight = start
	require.NoError(t, params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	lf := &limitFixture{fixture: f, hooks: hooks, operator: operator, account: sdk.MustAccAddressFromBech32(operator)}
	lf.server = keeper.NewMsgServerImpl(f.keeper, types.MsgServerDependencies{
		ValidatorSnapshotProvider: deterministicValidatorSnapshots{historicalEntries: 10_000}, TaskSafetyWindowProvider: staticTaskSafetyWindows{},
	})
	if start != 0 {
		// The first write takes the funds as unknown before it, so the row is begun
		// here and the tests look at later ranges.
		lf.to(limitStart)
		lf.book(t, limitStart, 0)
	}
	return lf
}

func (f *limitFixture) to(height uint64) { f.at(int64(height), econStart+height) }

func (f *limitFixture) limits(t *testing.T, from, to uint64) types.WorkerLimits {
	t.Helper()
	limits, known, err := f.keeper.WorkerLimitsBetween(f.ctx, f.operator, from, to)
	require.NoError(t, err)
	require.True(t, known)
	return limits
}

func (f *limitFixture) book(t *testing.T, height, value uint64) {
	t.Helper()
	require.NoError(t, f.keeper.RecordWorkerQuotaUsage(f.ctx, f.operator, height/100, value, height))
}

func (f *limitFixture) update(t *testing.T, change func(*types.HubParamsV2)) error {
	t.Helper()
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	meta, err := f.keeper.GetHubParamsMeta(f.ctx)
	require.NoError(t, err)
	change(&params)
	_, err = f.server.UpdateHubParams(f.ctx, &types.MsgUpdateHubParams{
		Authority: authtypes.NewModuleAddress(types.GovModuleName).String(), Params: params, ExpectedVersion: meta.ParamsVersion,
	})
	return err
}

// Every write that lowers a limit is found afterwards, also once the value is back up.
func TestWorkerLimitsFollowEachWrite(t *testing.T) {
	const at = uint64(1_020)
	total := limitBond + limitLent
	for name, tc := range map[string]struct {
		write     func(*testing.T, *limitFixture)
		bond      uint64
		quotaLeft uint64
		paused    bool
	}{
		"nothing":        {func(*testing.T, *limitFixture) {}, total, total / 2, false},
		"order recorded": {func(t *testing.T, f *limitFixture) { f.book(t, at, 100_000) }, total, total/2 - 100_000, false},
		"order recorded and settled": {func(t *testing.T, f *limitFixture) {
			f.book(t, at, 100_000)
			require.NoError(t, f.keeper.SettleWorkerQuota(f.ctx, f.operator, at/100, 100_000, 0, at))
		}, total, total/2 - 100_000, false},
		"order beyond the quota": {func(t *testing.T, f *limitFixture) { f.book(t, at, total) }, total, 0, false},
		"unstake": {func(t *testing.T, f *limitFixture) {
			_, _, err := f.keeper.BeginServiceUnstake(f.ctx, f.operator, 200_000, at)
			require.NoError(t, err)
		}, total - 200_000, (total - 200_000) / 2, false},
		"slash": {func(t *testing.T, f *limitFixture) { slashForFault(t, f.fixture, f.operator, "a", 300_000, at) }, total - 300_000, (total - 300_000) / 2, false},
		"slash of all": {func(t *testing.T, f *limitFixture) {
			slashForFault(t, f.fixture, f.operator, "a", limitBond+100_000, at)
		}, limitLent - 100_000, (limitLent - 100_000) / 2, false},
		"funds recalled in part": {func(t *testing.T, f *limitFixture) {
			f.hooks.set(f.operator, 150_000)
			require.NoError(t, f.keeper.OnBootstrapChanged(f.ctx, f.account))
		}, limitBond + 150_000, (limitBond + 150_000) / 2, false},
		"rewards take the place of funds": {func(t *testing.T, f *limitFixture) {
			f.bank.seedModule("pool", 150_000)
			f.hooks.set(f.operator, limitLent-150_000)
			require.NoError(t, f.keeper.CreditServiceBond(f.ctx, f.account, 150_000, "pool"))
		}, total, total / 2, false},
		"deposit": {func(t *testing.T, f *limitFixture) {
			f.bank.seedAccount(f.operator, 500_000)
			_, err := f.server.StakeService(f.ctx, &types.MsgStakeService{OperatorAddress: f.operator, Action: topUpServiceAction(300_000)})
			require.NoError(t, err)
		}, total, total / 2, false},
		"pause that ends in the same block": {func(t *testing.T, f *limitFixture) {
			for _, on := range []bool{true, false} {
				_, _, err := f.keeper.SetWorkerDispatchPause(f.ctx, f.operator, types.WorkerPauseReasonLateSubmission, on)
				require.NoError(t, err)
			}
		}, total, total / 2, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLimitFixture(t, limitStart)
			f.to(at)
			tc.write(t, f)
			for _, later := range []uint64{at, at + 300, at + 600} {
				f.to(later)
				got := f.limits(t, 1_000, at)
				require.Equal(t, []any{tc.bond, tc.quotaLeft, tc.paused}, []any{got.MinBond, got.MinQuotaLeft, got.Paused}, "seen from %d", later)
				before := f.limits(t, max(types.WorkerLimitWindowStart(later), 900), 999)
				require.Equal(t, []any{total, total / 2, false}, []any{before.MinBond, before.MinQuotaLeft, before.Paused}, "the range before is not touched")
			}
			require.NoError(t, f.keeper.EnsureServiceBondInvariant(f.ctx))
			requireLimitRoundTrip(t, f)
		})
	}
}

// requireLimitRoundTrip compares what the rows say before and after a restart.
func requireLimitRoundTrip(t *testing.T, f *limitFixture) {
	t.Helper()
	exported, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.Len(t, exported.WorkerLimitHistories, 1)
	require.NoError(t, exported.Validate())
	fresh := initFixture(t)
	fresh.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(fresh.ctx).WithChainID(sdk.UnwrapSDKContext(f.ctx).ChainID()).
		WithBlockHeight(sdk.UnwrapSDKContext(f.ctx).BlockHeight()).WithBlockTime(sdk.UnwrapSDKContext(f.ctx).BlockTime()))
	fresh.bank.balances = f.bank.balances
	fresh.keeper.SetEconomicsHooks(f.hooks, f.hooks, f.hooks)
	fresh.keeper.SetSettlementPeriods(fixedPeriods(100))
	require.NoError(t, fresh.keeper.InitGenesis(fresh.ctx, *exported))
	again, err := fresh.keeper.ExportGenesis(fresh.ctx)
	require.NoError(t, err)
	require.Equal(t, exported.WorkerLimitHistories, again.WorkerLimitHistories)
	require.Equal(t, exported.WorkerLimitTerms, again.WorkerLimitTerms)
	height := uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight())
	want := f.limits(t, types.WorkerLimitWindowStart(height), height)
	got, known, err := fresh.keeper.WorkerLimitsBetween(fresh.ctx, f.operator, types.WorkerLimitWindowStart(height), height)
	require.NoError(t, err)
	require.True(t, known)
	require.Equal(t, want, got)
}

// Changes that write no row of the node. Each is found by the next read alone, and
// also when a write to the node comes first.
func TestWorkerLimitsFindChangesWithoutAWrite(t *testing.T) {
	const at = uint64(1_020)
	total := limitBond + limitLent
	for name, tc := range map[string]struct {
		change    func(*testing.T, *limitFixture)
		bond      uint64
		quotaLeft uint64
	}{
		// Lower.
		"quota rate": {func(t *testing.T, f *limitFixture) {
			require.NoError(t, f.update(t, func(p *types.HubParamsV2) { p.Service.WorkerQuotaPeriodValueBpsOfBond = 1_000 }))
		}, total, total / 10},
		"settlement period switched on": {func(_ *testing.T, f *limitFixture) {
			f.keeper.SetSettlementPeriods(switchedPeriods{at})
		}, total, total / 2},
		"funds expire":     {func(_ *testing.T, f *limitFixture) { f.hooks.usable[f.operator] = 0 }, limitBond, limitBond / 2},
		"funds taken back": {func(_ *testing.T, f *limitFixture) { f.hooks.barred[f.operator] = true; f.hooks.set(f.operator, 0) }, limitBond, limitBond / 2},
		// Higher: the lowest value is the one before.
		"quota rate raised": {func(t *testing.T, f *limitFixture) {
			require.NoError(t, f.update(t, func(p *types.HubParamsV2) { p.Service.WorkerQuotaPeriodValueBpsOfBond = 9_000 }))
		}, total, total / 2},
	} {
		for _, written := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				f := newLimitFixture(t, limitStart)
				if name == "settlement period switched on" {
					f = newLimitFixture(t, 0)
					f.keeper.SetSettlementPeriods(fixedPeriods(0))
					params, err := f.keeper.Params.Get(f.ctx)
					require.NoError(t, err)
					params.WorkerLimitHistoryStartHeight = limitStart
					require.NoError(t, f.keeper.Params.Set(f.ctx, params))
					f.to(limitStart)
					f.book(t, limitStart, 0)
				}
				f.to(at - 1)
				before := f.limits(t, 1_000, at-1)
				require.Equal(t, total, before.MinBond)
				if written {
					f.book(t, at-1, 0)
				}
				f.to(at)
				tc.change(t, f)
				for _, later := range []uint64{at, at + 90, at + 600} {
					f.to(later)
					if written {
						f.book(t, later, 0)
					}
					got := f.limits(t, 1_000, min(later, 1_099))
					require.Equal(t, []uint64{tc.bond, tc.quotaLeft}, []uint64{got.MinBond, got.MinQuotaLeft}, "seen from %d", later)
				}
			})
		}
	}
}

// A tombstone writes the bond first and ends the funds after.
func TestWorkerLimitsAfterATombstone(t *testing.T) {
	f := newLimitFixture(t, limitStart)
	f.to(1_020)
	require.NoError(t, f.keeper.SetTombstone(f.ctx, f.operator, 1_020, "test"))
	require.True(t, f.hooks.barred[f.operator])
	f.to(1_050)
	limits := f.limits(t, 1_000, 1_050)
	require.LessOrEqual(t, limits.MinBond, limitBond)
	has, err := f.keeper.WorkerLimitHistory.Has(f.ctx, f.operator)
	require.NoError(t, err)
	require.False(t, has, "a node that left keeps no row")
	require.Zero(t, limits.MinBond, "and has no bond")
}

// A pause is still found when the node left afterwards, and when it came back.
func TestWorkerLimitsOfANodeThatLeft(t *testing.T) {
	pause := func(t *testing.T, f *limitFixture, on bool) {
		_, _, err := f.keeper.SetWorkerDispatchPause(f.ctx, f.operator, types.WorkerPauseReasonLateSubmission, on)
		require.NoError(t, err)
	}
	leave := func(t *testing.T, f *limitFixture) {
		bond, err := f.keeper.GetServiceBondState(f.ctx, f.operator)
		require.NoError(t, err)
		bond.Status, bond.ActiveBond, bond.EffectiveActiveBond = types.ServiceBondStatusExited, 0, 0
		bond.PauseReasons, bond.DispatchPaused = 0, false
		require.NoError(t, f.keeper.WriteServiceBondValue(f.ctx, f.operator, bond))
	}
	for name, end := range map[string]func(*testing.T, *limitFixture){
		"left": leave,
		"tombstone": func(t *testing.T, f *limitFixture) {
			require.NoError(t, f.keeper.SetTombstone(f.ctx, f.operator, 1_040, "test"))
			pause(t, f, false)
		},
		"came back": func(t *testing.T, f *limitFixture) {
			bond, err := f.keeper.GetServiceBondState(f.ctx, f.operator)
			require.NoError(t, err)
			leave(t, f)
			f.to(1_050)
			bond.PauseReasons, bond.DispatchPaused = 0, false
			require.NoError(t, f.keeper.WriteServiceBondValue(f.ctx, f.operator, bond))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLimitFixture(t, limitStart)
			f.to(1_020)
			pause(t, f, true)
			f.to(1_040)
			end(t, f)
			for _, later := range []uint64{1_050, 1_300, 1_620} {
				f.to(later)
				require.True(t, f.limits(t, 1_010, 1_035).Paused, "seen from %d", later)
			}
		})
	}
}

// A node that nothing was written for keeps the funds it has.
func TestWorkerLimitsOfANodeWithoutAWrite(t *testing.T) {
	f := newLimitFixture(t, 0)
	require.NoError(t, f.update(t, func(p *types.HubParamsV2) { p.WorkerLimitHistoryStartHeight = limitStart }))
	total := limitBond + limitLent
	for _, height := range []uint64{limitStart + 50, limitStart + 800, limitStart + 5_000} {
		f.to(height)
		limits := f.limits(t, height-50, height)
		require.Equal(t, []uint64{total, total / 2}, []uint64{limits.MinBond, limits.MinQuotaLeft})
	}
	has, err := f.keeper.WorkerLimitHistory.Has(f.ctx, f.operator)
	require.NoError(t, err)
	require.False(t, has)
	f.hooks.usable[f.operator] = 0
	require.Equal(t, limitBond, f.limits(t, limitStart+4_950, limitStart+5_000).MinBond, "the funds expired")
}

// The first write to a node may be a grant. The ranges before it do not count it.
func TestWorkerLimitsBeforeTheFirstWrite(t *testing.T) {
	f := newLimitFixture(t, 0)
	f.hooks.set(f.operator, 0)
	require.NoError(t, f.update(t, func(p *types.HubParamsV2) { p.WorkerLimitHistoryStartHeight = limitStart }))
	f.to(1_020)
	f.hooks.set(f.operator, limitLent)
	require.NoError(t, f.keeper.OnBootstrapChanged(f.ctx, f.account))
	f.to(1_120)
	require.Equal(t, limitBond, f.limits(t, 700, 999).MinBond)
	require.Equal(t, limitBond, f.limits(t, 1_000, 1_020).MinBond)
	require.Equal(t, limitBond+limitLent, f.limits(t, 1_100, 1_120).MinBond)
}

// Funds that ended and were renewed before anything was written in between.
func TestWorkerLimitsOfRenewedFunds(t *testing.T) {
	for name, tc := range map[string]struct{ renewed, bond uint64 }{
		"same amount": {limitLent, limitBond},
		"more":        {limitLent + 5, limitBond},
		"less":        {limitLent - 5, limitBond + limitLent - 5}, // only a recall leaves less, and it ends nothing
	} {
		t.Run(name, func(t *testing.T) {
			f := newLimitFixture(t, limitStart)
			f.to(1_020)
			f.book(t, 1_020, 0)
			f.to(1_030)
			f.hooks.usable[f.operator] = 0
			f.to(1_040)
			f.hooks.set(f.operator, tc.renewed)
			require.NoError(t, f.keeper.OnBootstrapChanged(f.ctx, f.account))
			f.to(1_060)
			require.Equal(t, tc.bond, f.limits(t, 1_000, 1_060).MinBond)
			f.to(1_200)
			require.Equal(t, limitBond+tc.renewed, f.limits(t, 1_100, 1_200).MinBond, "and in force again")
		})
	}
}

// A deposit and a new settlement period raise the limits with their height, without a
// write. The lowest value before stays what it was.
func TestWorkerLimitsRiseByHeight(t *testing.T) {
	f := newLimitFixture(t, limitStart)
	epoch := econTestParams().Epoch.EpochLengthBlocks
	start := 10 * epoch
	f.to(start - 20)
	f.book(t, start-20, 100_000)
	f.bank.seedAccount(f.operator, 1_000_000)
	_, err := f.server.StakeService(f.ctx, &types.MsgStakeService{OperatorAddress: f.operator, Action: topUpServiceAction(600_000)})
	require.NoError(t, err)
	f.to(start + 2*types.WorkerLimitRangeBlocks)
	total := limitBond + limitLent
	before := f.limits(t, start-20, start-20)
	require.Equal(t, total, before.MinBond)
	after := f.limits(t, start+types.WorkerLimitRangeBlocks, start+types.WorkerLimitRangeBlocks)
	// 400,000 of the deposit took the place of the funds.
	require.Equal(t, limitBond+600_000, after.MinBond)
	require.Equal(t, (limitBond+600_000)/2, after.MinQuotaLeft, "the order counts in the period before")
}

func TestWorkerLimitsKeepTheParametersInForce(t *testing.T) {
	f := newLimitFixture(t, limitStart)
	f.to(1_010)
	require.NoError(t, f.update(t, func(p *types.HubParamsV2) {
		p.Service.WorkerBondFloorByTier = []types.WorkerBondFloorV1{{ResourceTier: 1, MinBond: shared.NewAmount(5)}}
	}))
	f.to(1_020)
	require.NoError(t, f.update(t, func(p *types.HubParamsV2) { p.Service.WorkerBondOrderValueMultiple++ }))
	require.NoError(t, f.update(t, func(p *types.HubParamsV2) { p.Support.MaxModelSupportPruneItemsPerBlock++ }))
	f.to(1_040)
	heights := func(from, to uint64) (got []uint64) {
		for _, terms := range f.limits(t, from, to).Terms {
			got = append(got, terms.Height)
		}
		return got
	}
	require.Equal(t, []uint64{limitStart}, heights(1_000, 1_009))
	require.Equal(t, []uint64{limitStart, 1_010}, heights(1_000, 1_019))
	require.Equal(t, []uint64{1_010, 1_020}, heights(1_015, 1_040))
	require.Equal(t, []uint64{1_020}, heights(1_021, 1_040))
	requireLimitRoundTrip(t, f)
}

func TestWorkerLimitParameterRefusals(t *testing.T) {
	f := newLimitFixture(t, 0)
	f.to(1_000)
	set := func(height uint64) error {
		return f.update(t, func(p *types.HubParamsV2) { p.WorkerLimitHistoryStartHeight = height })
	}
	require.ErrorContains(t, set(1_000), "worker_limit_history_start_height")
	require.NoError(t, set(1_001))
	f.to(1_001)
	// The length of an epoch and the native token follow no governance message.
	require.Error(t, f.update(t, func(p *types.HubParamsV2) { p.Epoch.EpochLengthBlocks++ }))
	require.Error(t, f.update(t, func(p *types.HubParamsV2) { p.Phase0.NativeTokenEnabled = !p.Phase0.NativeTokenEnabled }))
	require.Error(t, f.update(t, func(p *types.HubParamsV2) {
		p.DispatchWeight.WeightRuleVersion, p.DispatchWeight.StakelessAdmission = types.WeightRuleVersionV2, true
	}))
	for i := 1; i < types.MaxWorkerLimitTerms; i++ {
		require.NoError(t, f.update(t, func(p *types.HubParamsV2) { p.Service.WorkerQuotaPeriodValueBpsOfBond++ }), "change %d", i)
	}
	require.ErrorIs(t, f.update(t, func(p *types.HubParamsV2) { p.Service.WorkerQuotaPeriodValueBpsOfBond++ }), types.ErrLimitExceeded)
	require.NoError(t, f.update(t, func(p *types.HubParamsV2) { p.Support.MaxModelSupportPruneItemsPerBlock++ }), "other parameters are free")
	f.to(3_000)
	require.NoError(t, f.update(t, func(p *types.HubParamsV2) { p.Service.WorkerQuotaPeriodValueBpsOfBond++ }))
	iter, err := f.keeper.WorkerLimitTerms.Iterate(f.ctx, nil)
	require.NoError(t, err)
	rows, err := iter.Values()
	require.NoError(t, err)
	require.Len(t, rows, 2)
}

// The history answers only for heights it covers.
func TestWorkerLimitsAreUnknownOutsideTheHistory(t *testing.T) {
	f := newLimitFixture(t, limitStart)
	known := func(from, to uint64) bool {
		_, known, err := f.keeper.WorkerLimitsBetween(f.ctx, f.operator, from, to)
		require.NoError(t, err)
		return known
	}
	require.True(t, known(300, 300))
	require.False(t, known(299, 300), "before the history began")
	require.False(t, known(300, 301), "a height to come")
	require.False(t, known(300, 299))
	f.to(5_000)
	require.True(t, known(4_300, 5_000))
	require.False(t, known(4_299, 5_000), "out of the window")
	limits, isKnown, err := f.keeper.WorkerLimitsBetween(f.ctx, hubAddress(t, 0x77), 4_900, 5_000)
	require.NoError(t, err)
	require.True(t, isKnown)
	require.Zero(t, limits.MinBond, "an address without a node has no bond")

	// Another start height makes the earlier rows void.
	require.NoError(t, f.update(t, func(p *types.HubParamsV2) { p.WorkerLimitHistoryStartHeight = 5_010 }))
	require.False(t, known(4_900, 5_000))
	f.to(5_020)
	require.False(t, known(5_009, 5_020))
	require.True(t, known(5_010, 5_020))
}

// Off, nothing is stored. The same writes use the same gas while the history is kept as
// they do before its start height is reached.
func TestWorkerLimitHistoryCostsNoGas(t *testing.T) {
	used := map[uint64]uint64{}
	const later = uint64(5_000)
	for _, start := range []uint64{0, limitStart, later} {
		f := newLimitFixture(t, start)
		f.to(1_020)
		meter := storetypes.NewInfiniteGasMeter()
		f.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithGasMeter(meter))
		f.book(t, 1_020, 100_000)
		require.NoError(t, f.keeper.SettleWorkerQuota(f.ctx, f.operator, 10, 100_000, 5, 1_020))
		_, _, err := f.keeper.BeginServiceUnstake(f.ctx, f.operator, 200_000, 1_020)
		require.NoError(t, err)
		used[start] = meter.GasConsumed()
		rows := 0
		require.NoError(t, f.keeper.WorkerLimitHistory.Walk(f.ctx, nil, func(string, types.WorkerLimitHistoryState) (bool, error) {
			rows++
			return false, nil
		}))
		require.Equal(t, start == limitStart, rows == 1)
		if start != limitStart {
			_, known, err := f.keeper.WorkerLimitsBetween(f.ctx, f.operator, 1_000, 1_020)
			require.NoError(t, err)
			require.False(t, known)
			exported, err := f.keeper.ExportGenesis(f.ctx)
			require.NoError(t, err)
			require.Empty(t, exported.WorkerLimitHistories)
			require.Empty(t, exported.WorkerLimitTerms)
		}
	}
	require.Equal(t, used[later], used[limitStart])
}

// The row stays the same size however often the node is written to.
func TestWorkerLimitRowIsBounded(t *testing.T) {
	f := newLimitFixture(t, limitStart)
	largest := 0
	for i := range uint64(400) {
		height := 1_000 + 7*i
		f.to(height)
		f.book(t, height, 10)
		_, _, err := f.keeper.SetWorkerDispatchPause(f.ctx, f.operator, types.WorkerPauseReasonLateSubmission, i%2 == 0)
		require.NoError(t, err)
		row, err := f.keeper.WorkerLimitHistory.Get(f.ctx, f.operator)
		require.NoError(t, err)
		require.LessOrEqual(t, len(row.Lows), int(types.WorkerLimitRanges))
		require.LessOrEqual(t, len(row.Pauses), types.MaxWorkerLimitPauses)
		largest = max(largest, row.Size())
	}
	require.Less(t, largest, 400)
	t.Logf("largest row: %d bytes", largest)
}

// A quota that is not set is no limit.
func TestWorkerLimitsWithoutAQuota(t *testing.T) {
	f := newLimitFixture(t, limitStart)
	f.keeper.SetSettlementPeriods(fixedPeriods(0))
	f.to(2_000)
	require.Equal(t, uint64(math.MaxUint64), f.limits(t, 1_500, 2_000).MinQuotaLeft)
}
