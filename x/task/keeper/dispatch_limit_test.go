package keeper

import (
	"math/rand"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/task/types"
)

var _ hubtypes.SettlementPeriodReader = Keeper{}

// limitHistoryHub turns the history on.
type limitHistoryHub struct {
	types.HubKeeper
	start uint64
}

func (h limitHistoryHub) GetHubParams(ctx sdk.Context) hubtypes.HubParamsSnapshot {
	params := h.HubKeeper.GetHubParams(ctx)
	params.WorkerLimitHistoryStartHeight = h.start
	return params
}

// c3LimitHistoryHub does the same for the C3 fixture, whose Hub is also asked for
// more than the interface has.
type c3LimitHistoryHub struct {
	c3HubStub
	start uint64
}

func (h c3LimitHistoryHub) GetHubParams(ctx sdk.Context) hubtypes.HubParamsSnapshot {
	params := h.c3HubStub.GetHubParams(ctx)
	params.WorkerLimitHistoryStartHeight = h.start
	return params
}

type numberedPeriod struct {
	period uint64
	set    bool
}

// TestSettlementPeriodStartsMatchTheRule changes the period length and the V1 switch
// at random and compares the periods read back with the ones each block had.
func TestSettlementPeriodStartsMatchTheRule(t *testing.T) {
	compared, changes := 0, 0
	for seed := int64(0); seed < 12; seed++ {
		random := rand.New(rand.NewSource(seed))
		f := newV1FixtureUndispatched(t, false)
		require.NoError(t, f.keeper.V1.PeriodBase.Remove(f.ctx))
		since := uint64(1_000)
		f.keeper.hubKeeper = limitHistoryHub{f.keeper.hubKeeper, since}
		params := f.v1Params
		if seed%3 == 0 {
			params = types.DefaultTaskParams()
			params.Verification.BatchSettlementPeriodBlocks = 90
		}
		params.Verification.V1ProtocolEnabled = false
		require.NoError(t, f.keeper.Params.Set(f.ctx, params))
		seen := map[uint64]map[numberedPeriod]bool{}
		look := func(height uint64) {
			period, ok, err := f.keeper.periodOf(f.at(int64(height)), height, params)
			require.NoError(t, err)
			if !ok {
				period = 0
			}
			if seen[height] == nil {
				seen[height] = map[numberedPeriod]bool{}
			}
			seen[height][numberedPeriod{period, ok}] = true
		}
		for height := since - 50; height < since+3_000; height++ {
			look(height)
			if random.Intn(110) != 0 {
				continue
			}
			next := params
			next.Verification.BatchSettlementPeriodBlocks = []uint64{0, 60, 90, 250}[random.Intn(4)]
			if seed%3 != 0 {
				next.Verification.V1ProtocolEnabled = next.Verification.BatchSettlementPeriodBlocks != 0 && random.Intn(2) == 0
			}
			ctx := f.at(int64(height))
			require.NoError(t, f.keeper.trackDispatchLimitTerms(ctx, params, next, func() error {
				if err := f.keeper.v1OnParamsUpdate(ctx, params, next, height); err != nil {
					return err
				}
				return f.keeper.Params.Set(ctx, next)
			}))
			params = next
			changes++
			look(height)
			if height < since {
				continue
			}

			from := max(since, hubtypes.WorkerLimitWindowStart(height))
			starts, err := f.keeper.SettlementPeriodStarts(ctx, since, from, height)
			require.NoError(t, err)
			for at := from; at <= height; at++ {
				got := map[numberedPeriod]bool{}
				for i, start := range starts {
					if start.Height <= at && (i+1 == len(starts) || starts[i+1].Height > at || starts[i+1].Height == at && starts[i+1].Changed) {
						got[numberedPeriod{start.Period, !start.Unset}] = true
					}
				}
				require.Equal(t, seen[at], got, "seed %d height %d read at %d", seed, at, height)
				compared++
			}
		}
	}
	t.Logf("%d parameter changes, %d heights compared", changes, compared)
	require.Greater(t, changes, 200)
	require.Greater(t, compared, 100_000)
}

func TestTaskParamsUpdateKeepsDispatchLimitTerms(t *testing.T) {
	f := newV1C3Fixture(t)
	f.keeper.hubKeeper = c3LimitHistoryHub{f.keeper.hubKeeper.(c3HubStub), 500}
	update := func(height int64, change func(*types.TaskParamsV1)) {
		t.Helper()
		f.ctx = sdk.UnwrapSDKContext(f.at(height))
		params, err := f.keeper.Params.Get(f.ctx)
		require.NoError(t, err)
		version := uint64(0)
		if meta, err := f.keeper.GetTaskParamsMeta(f.ctx); err == nil {
			version = meta.ParamsVersion
		}
		change(&params)
		_, err = NewMsgServerImpl(f.keeper).UpdateTaskParams(f.ctx, &types.MsgUpdateTaskParams{ExpectedVersion: version, Params: params, Authority: f.authority})
		require.NoError(t, err)
	}
	rows := func() []types.DispatchLimitTermsState {
		rows, err := f.keeper.storedDispatchLimitTerms(f.ctx)
		require.NoError(t, err)
		return rows
	}
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	grace := params.Verification.PausePropagationGraceBlocks
	before := params.Verification.BatchSettlementPeriodBlocks

	update(499, func(p *types.TaskParamsV1) { p.Verification.PausePropagationGraceBlocks++ })
	require.Empty(t, rows(), "the history did not begin yet")
	update(600, func(p *types.TaskParamsV1) { p.Generation.TopKMax++ })
	require.Empty(t, rows(), "another parameter")
	update(700, func(p *types.TaskParamsV1) { p.Verification.PausePropagationGraceBlocks++ })
	require.Equal(t, []types.DispatchLimitTermsState{
		{Height: 500, BatchSettlementPeriodBlocks: before, Scheduled: true, PausePropagationGraceBlocks: grace + 1},
		{Height: 700, BatchSettlementPeriodBlocks: before, Scheduled: true, PausePropagationGraceBlocks: grace + 2},
	}, rows())
}

// A pause is found after it ended, for the orders it held back.
func TestModelEnvPausesAreKeptAfterTheyEnd(t *testing.T) {
	f := newV1C3Fixture(t)
	f.keeper.hubKeeper = limitHistoryHub{f.keeper.hubKeeper, 1_000}
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	grace := params.Verification.PausePropagationGraceBlocks
	set := func(height int64, change func(*types.ModelEnvVerifyBacklogState)) {
		t.Helper()
		backlog, err := f.keeper.v1Backlog(f.at(height), f.modelID, c3Env)
		require.NoError(t, err)
		change(&backlog)
		require.NoError(t, f.keeper.v1SetBacklog(f.at(height), backlog))
	}
	paused := func(now int64, submit, from, to uint64) bool {
		t.Helper()
		paused, known, err := f.keeper.ModelEnvPausedForOrder(f.at(now), f.modelID, c3Env, submit, from, to)
		require.NoError(t, err)
		require.True(t, known)
		return paused
	}
	set(1_010, func(b *types.ModelEnvVerifyBacklogState) { b.PausedNewDispatch, b.PausedAtHeight = true, 1_010 })
	set(1_015, func(b *types.ModelEnvVerifyBacklogState) { b.UncoveredSinceHeight = 1_015 })
	require.True(t, paused(1_020, 1_011+grace, 1_010, 1_020), "it lasts")
	set(1_030, func(b *types.ModelEnvVerifyBacklogState) { b.PausedNewDispatch, b.PausedAtHeight = false, 0 })
	set(1_040, func(b *types.ModelEnvVerifyBacklogState) { b.UncoveredSinceHeight = 0 })
	set(1_050, func(b *types.ModelEnvVerifyBacklogState) { b.RefArbInflight++ })
	for _, tc := range []struct {
		submit, from, to uint64
		want             bool
	}{
		{1_011 + grace, 1_010, 1_050, true},
		{1_010 + grace, 1_010, 1_050, false}, // submitted before the pause was known
		{1_011 + grace, 1_001, 1_009, false},
		{1_011 + grace, 1_031, 1_050, false}, // the other pause does not hold this order
		{1_016 + grace, 1_031, 1_050, true},
		{1_016 + grace, 1_040, 1_040, true},
		{1_016 + grace, 1_041, 1_050, false},
	} {
		require.Equal(t, tc.want, paused(1_100, tc.submit, tc.from, tc.to), "%+v", tc)
	}
	_, known, err := f.keeper.ModelEnvPausedForOrder(f.at(1_100), f.modelID, c3Env, 1, 999, 1_050)
	require.NoError(t, err)
	require.False(t, known)

	genesis := types.GenesisState{}
	require.NoError(t, f.keeper.exportDispatchLimits(f.ctx, &genesis))
	require.Len(t, genesis.ModelEnvPauseHistories, 1)
	require.Len(t, genesis.ModelEnvPauseHistories[0].Pauses, 2)
	fresh := newV1C3Fixture(t)
	require.NoError(t, fresh.keeper.initDispatchLimits(fresh.ctx, genesis))
	again := types.GenesisState{}
	require.NoError(t, fresh.keeper.exportDispatchLimits(fresh.ctx, &again))
	require.Equal(t, genesis, again)

	// The row is bounded, and pauses out of the window go.
	for i := range int64(40) {
		set(1_200+2*i, func(b *types.ModelEnvVerifyBacklogState) {
			b.PausedNewDispatch, b.PausedAtHeight = true, uint64(1_200+2*i)
		})
		set(1_201+2*i, func(b *types.ModelEnvVerifyBacklogState) { b.PausedNewDispatch, b.PausedAtHeight = false, 0 })
	}
	row, err := f.keeper.ModelEnvPauses.Get(f.ctx, v1BacklogKey(f.modelID, c3Env))
	require.NoError(t, err)
	require.Len(t, row.Pauses, types.MaxModelEnvPauses)
	require.Equal(t, uint64(1_010), row.Pauses[0].StartHeight, "the earliest are joined")
	require.True(t, paused(1_300, 1_300+grace, 1_200, 1_200))
	set(5_000, func(b *types.ModelEnvVerifyBacklogState) { b.PausedNewDispatch, b.PausedAtHeight = true, 5_000 })
	set(5_001, func(b *types.ModelEnvVerifyBacklogState) { b.PausedNewDispatch, b.PausedAtHeight = false, 0 })
	row, err = f.keeper.ModelEnvPauses.Get(f.ctx, v1BacklogKey(f.modelID, c3Env))
	require.NoError(t, err)
	require.Len(t, row.Pauses, 1)
}

func TestDispatchLimitsAreNotKeptWhenOff(t *testing.T) {
	f := newV1C3Fixture(t)
	for _, on := range []bool{true, false} {
		backlog, err := f.keeper.v1Backlog(f.ctx, f.modelID, c3Env)
		require.NoError(t, err)
		backlog.PausedNewDispatch, backlog.PausedAtHeight = on, 40
		require.NoError(t, f.keeper.v1SetBacklog(f.at(50), backlog))
	}
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	next := params
	next.Verification.PausePropagationGraceBlocks++
	require.NoError(t, f.keeper.trackDispatchLimitTerms(f.ctx, params, next, func() error { return f.keeper.Params.Set(f.ctx, next) }))
	genesis := types.GenesisState{}
	require.NoError(t, f.keeper.exportDispatchLimits(f.ctx, &genesis))
	require.Empty(t, genesis.DispatchLimitTerms)
	require.Empty(t, genesis.ModelEnvPauseHistories)
}

func TestDispatchLimitGenesisIsChecked(t *testing.T) {
	good := types.ModelEnvPauseHistoryState{ModelId: bytes32(1), EnvClassId: "env", Pauses: []types.ModelEnvPauseSpanState{
		{StartHeight: 5, EndHeight: 9, Reason: types.V1BacklogPauseReasonReference}, {StartHeight: 2, EndHeight: 11, Reason: types.V1BacklogPauseReasonUncovered},
	}}
	base := types.DefaultGenesis()
	base.ModelEnvPauseHistories = []types.ModelEnvPauseHistoryState{good}
	base.DispatchLimitTerms = []types.DispatchLimitTermsState{{Height: 3}, {Height: 3}, {Height: 8}}
	require.NoError(t, base.Validate())
	for name, change := range map[string]func(*types.GenesisState){
		"terms out of order": func(g *types.GenesisState) {
			g.DispatchLimitTerms = []types.DispatchLimitTermsState{{Height: 4}, {Height: 3}}
		},
		"too many terms": func(g *types.GenesisState) {
			g.DispatchLimitTerms = make([]types.DispatchLimitTermsState, types.MaxDispatchLimitTerms+1)
		},
		"pair twice":     func(g *types.GenesisState) { g.ModelEnvPauseHistories = append(g.ModelEnvPauseHistories, good) },
		"no environment": func(g *types.GenesisState) { g.ModelEnvPauseHistories[0].EnvClassId = "" },
		"short model id": func(g *types.GenesisState) { g.ModelEnvPauseHistories[0].ModelId = []byte{1} },
		"unknown reason": func(g *types.GenesisState) {
			g.ModelEnvPauseHistories[0].Pauses = []types.ModelEnvPauseSpanState{{EndHeight: 1, Reason: 9}}
		},
		"ends early": func(g *types.GenesisState) {
			g.ModelEnvPauseHistories[0].Pauses = []types.ModelEnvPauseSpanState{{StartHeight: 2, EndHeight: 1, Reason: 1}}
		},
		"too many pauses": func(g *types.GenesisState) {
			g.ModelEnvPauseHistories[0].Pauses = make([]types.ModelEnvPauseSpanState, types.MaxModelEnvPauses+1)
		},
	} {
		bad := *base
		bad.ModelEnvPauseHistories = []types.ModelEnvPauseHistoryState{good}
		change(&bad)
		require.Error(t, bad.Validate(), name)
	}
}
