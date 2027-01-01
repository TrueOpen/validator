package keeper

import (
	"fmt"
	"slices"
	"testing"

	"cosmossdk.io/collections"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

const (
	panelNoSeats    = types.V1PanelUnresolvedReasonV1_V1_PANEL_UNRESOLVED_REASON_V1_NO_SEATS
	panelNoMajority = types.V1PanelUnresolvedReasonV1_V1_PANEL_UNRESOLVED_REASON_V1_NO_MAJORITY

	concludedPass       = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS
	concludedGray       = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_GRAY
	concludedReject     = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT
	concludedUnverified = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT

	stageAwaitingSeats = types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_ASSIGNMENT
	stageVerifying     = types.V1PanelStageV1_V1_PANEL_STAGE_V1_VERIFYING
)

// What a seat does: it votes, commits without a reveal, or never commits.
const (
	seatPass    = "pass"
	seatGray    = "gray"
	seatHard    = "hard"
	seatInvalid = "invalid"
	seatSilent  = "silent"
	seatAbsent  = "absent"
)

// seatUnits votes to pass and measures a quantity.
func seatUnits(units uint64) string { return fmt.Sprintf("units %d", units) }

func seatResult(act string) c3Result {
	r := c3Pass()
	if _, err := fmt.Sscanf(act, "units %d", &r.units); err == nil {
		return r
	}
	switch act {
	case seatGray:
		r.mean = 50_000
	case seatHard:
		r.mean = 400_000
	}
	return r
}

// shortWindows shortens the windows of the panel, so that a test that runs them out
// takes fewer blocks. It runs before the dispatch freezes the task's parameters.
func (f *v1C3Fixture) shortWindows(t *testing.T) {
	t.Helper()
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	v := &params.Verification
	v.VerifyWindowBlocks, v.PrimaryCommitWindowBlocks, v.BackupCommitWindowBlocks, v.ReferenceWindowBlocks = 100, 40, 30, 30
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	f.v1Params = params
}

func (f *v1C3Fixture) references(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		f.addReference(t, c3Addr(0xe1+byte(i)))
	}
}

func (f *v1C3Fixture) take(t *testing.T, step int, operators ...string) {
	t.Helper()
	for _, operator := range operators {
		raw, err := f.keeper.addressCodec.StringToBytes(operator)
		require.NoError(t, err)
		for range int(f.v1Params.Verification.DefaultVerifierMaxConcurrent) {
			require.NoError(t, f.keeper.v1AddInflight(f.ctx, raw, step))
		}
	}
}

func (f *v1C3Fixture) backlog(t *testing.T) types.ModelEnvVerifyBacklogState {
	t.Helper()
	backlog, err := f.keeper.v1Backlog(f.ctx, f.modelID, c3Env)
	require.NoError(t, err)
	return backlog
}

// step runs one block, with a Task Builder heartbeating, and returns its unresolved
// panels.
func (f *v1C3Fixture) step(t *testing.T, height uint64) []*types.EventV1PanelUnresolved {
	t.Helper()
	if height%15 == 0 {
		f.at(int64(height))
		require.NoError(t, f.heartbeat(height, height, f.builders[0]))
	}
	return unresolvedIn(t, f.block(t, height))
}

func unresolvedIn(t *testing.T, events sdk.Events) []*types.EventV1PanelUnresolved {
	t.Helper()
	var out []*types.EventV1PanelUnresolved
	for _, event := range events {
		if event.Type != "task.v1.EventV1PanelUnresolved" {
			continue
		}
		parsed, err := sdk.ParseTypedEvent(abci.Event(event))
		require.NoError(t, err)
		out = append(out, parsed.(*types.EventV1PanelUnresolved))
	}
	return out
}

func votesOf(t *testing.T, f *v1C3Fixture) map[string]types.V1PanelVoteState {
	t.Helper()
	votes, err := f.keeper.v1PanelVotes(f.ctx, f.taskID)
	require.NoError(t, err)
	out := map[string]types.V1PanelVoteState{}
	for _, vote := range votes {
		out[vote.Verifier] = vote
	}
	return out
}

func woken(panel types.V1PanelAssignmentState) int {
	n := 0
	if panel.BackupRefActivated {
		n++
	}
	for _, activated := range panel.BackupIndActivated {
		if activated {
			n++
		}
	}
	return n
}

// panelRun is how a panel ended.
type panelRun struct {
	height     uint64
	woken      int
	unresolved []*types.EventV1PanelUnresolved
	// voted is every operator whose vote was accepted, acts what each was to do.
	voted []string
	acts  map[string]string
}

// earns reports whether a seat of a panel of up to three votes is paid: its vote is on
// the side of the conclusion.
func (run panelRun) earns(seat string, conclusion types.AuditConclusionV1) bool {
	if !slices.Contains(run.voted, seat) || conclusion == concludedUnverified {
		return false
	}
	return (run.acts[seat] == seatPass) == (conclusion == concludedPass)
}

// everySeat is the first panel, then its substitutes in the order they are woken.
func everySeat(panel types.V1PanelAssignmentState) []string {
	panel.BackupRefActivated, panel.BackupIndActivated = false, make([]bool, len(panel.BackupIndependentVerifiers))
	return append(slices.Clone(panel.PrimaryVerifiers), v1PanelSubstitutes(panel)...)
}

// play has every seat act from height on until the task concludes: acts of the first
// panel by seat, then of the substitutes in the order they are woken.
func (f *v1C3Fixture) play(t *testing.T, height uint64, acts ...string) panelRun {
	t.Helper()
	panel := f.panel(t)
	f.ctx = sdk.UnwrapSDKContext(f.ctx).WithEventManager(sdk.NewEventManager())
	of := map[string]string{}
	for i, operator := range everySeat(panel) {
		if i < len(acts) {
			of[operator] = acts[i]
		} else {
			of[operator] = seatAbsent
		}
	}
	run := panelRun{acts: of}
	for limit := height + 20_000; f.hasPanel(t); height++ {
		require.Less(t, height, limit, "the task never ends")
		run.height = height
		for _, operator := range f.panel(t).SeatOccupants {
			if operator == "" || !f.hasPanel(t) {
				continue
			}
			vote, act, open := votesOf(t, f)[operator], of[operator], f.panel(t).EarlyRevealOpen
			switch {
			case act == seatAbsent || vote.Revealed:
			case act == seatInvalid:
				if !open {
					f.mustReport(t, height, pbEvidence, operator)
					run.voted = append(run.voted, operator)
				}
			case len(vote.CommitHash) == 0 && !open:
				require.NoError(t, f.commit(t, operator, seatResult(act), height))
			case len(vote.CommitHash) != 0 && open && act != seatSilent:
				require.NoError(t, f.reveal(t, operator, seatResult(act), height))
				run.voted = append(run.voted, operator)
			}
		}
		if !f.hasPanel(t) {
			run.unresolved = append(run.unresolved, unresolvedIn(t, sdk.UnwrapSDKContext(f.ctx).EventManager().Events())...)
			return run
		}
		before := f.panel(t)
		run.woken = woken(before)
		run.unresolved = append(run.unresolved, f.step(t, height)...)
		if !f.hasPanel(t) {
			return run
		}
		after := f.panel(t)
		run.woken = woken(after)
		if before.EarlyRevealOpen && after.EarlyRevealOpen {
			require.Equal(t, woken(before), woken(after), "nobody is woken while the reveals are open")
		}
		if after.EarlyRevealOpen {
			require.GreaterOrEqual(t, after.VerifyDeadlineHeight, after.RevealOpenHeight+types.V1RevealMarginBlocks)
		}
		counted := 0
		for _, vote := range votesOf(t, f) {
			if vote.Revealed {
				counted++
			}
			if !vote.Revealed && !vote.Missed {
				counted++
				require.True(t, vote.HoldsInflight)
			}
		}
		most := types.V1PanelPrimarySeats
		if f.meta(t).TriggerKind == types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_BILLING_PENDING {
			most++
		}
		require.LessOrEqual(t, counted, most)
	}
	return run
}

func (f *v1C3Fixture) requireUnresolved(t *testing.T, run panelRun, reason types.V1PanelUnresolvedReasonV1, votes int) {
	t.Helper()
	require.Len(t, run.unresolved, 1)
	event := run.unresolved[0]
	require.Equal(t, reason, event.Reason)
	require.Equal(t, uint32(votes), event.ValidVotes)
	require.Equal(t, f.taskID, event.TaskId)
	require.Equal(t, f.worker, event.Worker)
	require.Equal(t, f.modelID, event.ModelId)
	require.Equal(t, c3Env, event.EnvClassId)
	require.Equal(t, uint64(1), f.backlog(t).ReferenceTimeouts)
}

// requirePanelGone checks what a concluded panel leaves behind: no slot, no obligation,
// no backlog and no deadline.
func (f *v1C3Fixture) requirePanelGone(t *testing.T, operators ...string) {
	t.Helper()
	require.False(t, f.hasPanel(t))
	for _, operator := range operators {
		require.Zero(t, f.inflight(t, operator), operator)
		raw, err := f.keeper.addressCodec.StringToBytes(operator)
		require.NoError(t, err)
		listed, err := f.keeper.V1C3.VerifierTaskIdx.Has(f.ctx, collections.Join(types.AddrKey(raw), types.Hash32Key(f.taskID)))
		require.NoError(t, err)
		require.False(t, listed, operator)
	}
	backlog := f.backlog(t)
	require.Zero(t, backlog.RefArbInflight)
	require.Zero(t, backlog.InflightPanels)
	due, err := f.keeper.V1C3.PanelDue.Iterate(f.ctx, nil)
	require.NoError(t, err)
	require.False(t, due.Valid())
	require.NoError(t, due.Close())
	queued, err := f.keeper.V1C3.AssignQueue.Iterate(f.ctx, nil)
	require.NoError(t, err)
	require.False(t, queued.Valid())
	require.NoError(t, queued.Close())
	drawQueued, err := f.keeper.V1C3.DrawQueue.Iterate(f.ctx, nil)
	require.NoError(t, err)
	require.False(t, drawQueued.Valid())
	require.NoError(t, drawQueued.Close())
	unseated, err := f.keeper.V1C3.Unseated.Iterate(f.ctx, nil)
	require.NoError(t, err)
	require.False(t, unseated.Valid())
	require.NoError(t, unseated.Close())
	rounds, err := f.keeper.V1C3.DrawRound.Iterate(f.ctx, nil)
	require.NoError(t, err)
	require.False(t, rounds.Valid())
	require.NoError(t, rounds.Close())
}

// Every number of votes the first reveals can leave, with the substitutes voting or
// not. The first three acts are of the first panel, the others of the substitutes.
func TestPanelGoesOnUntilAMajority(t *testing.T) {
	for _, tc := range []struct {
		acts  []string
		want  types.AuditConclusionV1
		woken int
		votes int // of an unresolved panel
	}{
		// Three votes always give a majority.
		{[]string{seatPass, seatPass, seatPass}, concludedPass, 0, 0},
		{[]string{seatPass, seatPass, seatHard}, concludedPass, 0, 0},
		{[]string{seatGray, seatHard, seatPass}, concludedGray, 0, 0},
		{[]string{seatHard, seatHard, seatPass}, concludedReject, 0, 0},
		// Two equal votes conclude without the third.
		{[]string{seatPass, seatPass, seatSilent}, concludedPass, 0, 0},
		{[]string{seatHard, seatSilent, seatHard}, concludedReject, 0, 0},
		{[]string{seatGray, seatSilent, seatHard}, concludedGray, 0, 0},
		// One to one: one substitute decides.
		{[]string{seatPass, seatGray, seatSilent, seatPass}, concludedPass, 1, 0},
		{[]string{seatPass, seatGray, seatSilent, seatGray}, concludedGray, 1, 0},
		{[]string{seatPass, seatHard, seatSilent, seatHard}, concludedReject, 1, 0},
		// It does not vote: no other is woken.
		{[]string{seatPass, seatHard, seatSilent, seatAbsent, seatPass}, concludedUnverified, 1, 2},
		{[]string{seatPass, seatHard, seatSilent, seatSilent, seatHard}, concludedUnverified, 1, 2},
		// One vote: it may still be joined by a second one.
		{[]string{seatPass, seatSilent, seatSilent, seatPass, seatHard}, concludedPass, 1, 0},
		{[]string{seatPass, seatSilent, seatSilent, seatHard, seatHard}, concludedUnverified, 1, 2},
		{[]string{seatPass, seatSilent, seatSilent, seatAbsent, seatPass}, concludedUnverified, 1, 1},
		// No vote: one more is no majority, and nobody is woken.
		{[]string{seatSilent, seatSilent, seatSilent, seatHard, seatHard}, concludedUnverified, 0, 0},
		{[]string{seatAbsent, seatAbsent, seatAbsent, seatPass, seatPass}, concludedUnverified, 0, 0},
		// A seat that never commits is replaced once, and that was the substitute.
		{[]string{seatAbsent, seatPass, seatPass, seatPass}, concludedPass, 1, 0},
		{[]string{seatAbsent, seatPass, seatHard, seatHard}, concludedReject, 1, 0},
		{[]string{seatAbsent, seatPass, seatHard, seatAbsent, seatPass}, concludedUnverified, 1, 2},
		{[]string{seatAbsent, seatSilent, seatSilent, seatSilent, seatPass}, concludedUnverified, 1, 0},
		{[]string{seatAbsent, seatAbsent, seatPass, seatPass, seatHard}, concludedPass, 1, 0},
		{[]string{seatAbsent, seatAbsent, seatPass, seatHard, seatPass}, concludedUnverified, 1, 2},
		{[]string{seatAbsent, seatAbsent, seatPass, seatAbsent, seatPass}, concludedUnverified, 1, 1},
	} {
		t.Run(fmt.Sprint(tc.acts), func(t *testing.T) {
			f := newV1C3Fixture(t)
			f.shortWindows(t)
			f.references(t, 5)
			f.sampleAndLock(t)
			panel := f.panel(t)
			seats := append(slices.Clone(panel.PrimaryVerifiers), v1PanelSubstitutes(panel)...)
			require.Len(t, seats, 5)
			run := f.play(t, 20, tc.acts...)
			require.Equal(t, tc.want, f.meta(t).Conclusion)
			require.Equal(t, tc.woken, run.woken)
			v := f.v1Params.Verification
			require.LessOrEqual(t, run.height, 15+v.VerifyWindowBlocks+v.BackupCommitWindowBlocks+types.V1RevealMarginBlocks)
			if tc.want == concludedUnverified {
				f.requireUnresolved(t, run, panelNoMajority, tc.votes)
				settlement, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
				require.NoError(t, err)
				require.NotEqual(t, shared.NewAmount(0), settlement.WorkerNet, "the Worker is paid")
				require.Equal(t, shared.NewAmount(v1VerifyShare), settlement.WaivedVerifyShare, "the verification fee stays with the user")
			} else {
				require.Empty(t, run.unresolved)
			}
			for _, seat := range seats {
				require.Equal(t, run.earns(seat, tc.want), cf1Owed(t, f, seat) != 0, seat)
			}
			require.Empty(t, f.penalties(t))
			f.requirePanelGone(t, seats...)
			f.requireC2Conserved(t)
		})
	}
}

// The votes of the first round stand while a substitute works; it commits in a whole
// window of its own, and its commitment opens the reveals at once.
func TestSubstituteOfASupplementaryRound(t *testing.T) {
	f := newV1C3Fixture(t)
	f.references(t, 5)
	f.sampleAndLock(t)
	panel := f.panel(t)
	first := panel.PrimaryVerifiers
	substitutes := v1PanelSubstitutes(panel)
	for i, act := range []string{seatPass, seatHard, seatPass} {
		require.NoError(t, f.commit(t, first[i], seatResult(act), 20))
	}
	require.NoError(t, f.reveal(t, first[0], seatResult(seatPass), 21))
	require.NoError(t, f.reveal(t, first[1], seatResult(seatHard), 21))
	deadline := f.panel(t).VerifyDeadlineHeight
	for height := uint64(22); height < deadline; height++ {
		require.Empty(t, f.step(t, height))
	}
	require.Zero(t, woken(f.panel(t)), "nobody is woken while a reveal may still come")
	f.step(t, deadline)

	panel = f.panel(t)
	v := f.v1Params.Verification
	require.Equal(t, 1, woken(panel))
	require.False(t, panel.EarlyRevealOpen)
	require.Equal(t, []string{first[0], first[1], substitutes[0]}, panel.SeatOccupants)
	require.Equal(t, deadline+v.BackupCommitWindowBlocks, panel.BackupCommitDeadlineHeight)
	require.Equal(t, panel.BackupCommitDeadlineHeight+types.V1RevealMarginBlocks, panel.VerifyDeadlineHeight)
	require.Equal(t, uint64(1), f.backlog(t).RefArbInflight, "a held up task counts in the backlog")
	votes := votesOf(t, f)
	require.True(t, votes[first[0]].Revealed)
	require.True(t, votes[first[1]].Revealed)
	require.True(t, votes[first[2]].Missed)
	require.Error(t, f.reveal(t, first[2], seatResult(seatPass), deadline+1), "its time to reveal is over")
	require.Error(t, f.commit(t, first[0], seatResult(seatHard), deadline+1), "a vote is not changed")
	require.Error(t, f.commit(t, substitutes[1], seatResult(seatPass), deadline+1), "it has no seat")

	require.NoError(t, f.commit(t, substitutes[0], seatResult(seatPass), deadline+5))
	require.True(t, f.panel(t).EarlyRevealOpen)
	require.NoError(t, f.reveal(t, substitutes[0], seatResult(seatPass), deadline+6))
	require.Equal(t, concludedPass, f.meta(t).Conclusion)
	f.requirePanelGone(t, append(slices.Clone(first), substitutes...)...)
}

// The second substitute stands in for a first one that cannot serve when it is reached.
func TestSecondSubstituteStandsInForTheFirst(t *testing.T) {
	f := newV1C3Fixture(t)
	f.shortWindows(t)
	f.references(t, 5)
	f.sampleAndLock(t)
	seats := everySeat(f.panel(t))
	_, err := f.server.SetReferenceVerifiers(f.at(19), &types.MsgSetReferenceVerifiers{Authority: f.authority, Entries: []types.ReferenceVerifierEntry{{
		OperatorAddress: seats[3], Active: false, ModelIds: [][]byte{f.modelID}, EnvClassIds: []string{c3Env},
	}}})
	require.NoError(t, err)
	run := f.play(t, 20, seatPass, seatHard, seatSilent, seatPass, seatHard)
	require.Equal(t, concludedReject, f.meta(t).Conclusion)
	require.Equal(t, []string{seats[0], seats[1], seats[4]}, run.voted)
	require.NotContains(t, votesOf(t, f), seats[3])
	f.requirePanelGone(t, seats...)
}

// Substitutes are drawn to the number the parameters set, busy or not, and no seat is
// drawn twice.
func TestSubstitutesOfAReferencePanel(t *testing.T) {
	draw := func(count uint32, references int, busy ...string) types.V1PanelAssignmentState {
		f := newV1C3Fixture(t)
		f.v1Params.Verification.BackupVerifierCount = count
		require.NoError(t, f.v1Params.Validate())
		require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
		f.references(t, references)
		f.take(t, 1, busy...)
		f.dispatch(t, 5)
		f.sample(t)
		return f.panel(t)
	}
	for references, want := range map[int]int{3: 0, 4: 1, 5: 2, 6: 2} {
		panel := draw(2, references)
		require.Len(t, panel.PrimaryVerifiers, 3)
		substitutes := v1PanelSubstitutes(panel)
		require.Len(t, substitutes, want)
		require.Len(t, panel.BackupIndependentVerifiers, max(want-1, 0), "the second one is in the list")
		all := append(slices.Clone(panel.PrimaryVerifiers), substitutes...)
		slices.Sort(all)
		require.Len(t, slices.Compact(all), 3+want)
	}
	require.Len(t, v1PanelSubstitutes(draw(1, 6)), 1)

	busy := []string{c3Addr(0xe2), c3Addr(0xe4)}
	panel := draw(2, 5, busy...)
	require.ElementsMatch(t, busy, v1PanelSubstitutes(panel), "the only two left are drawn although they are busy")
}

// The second substitute is of the reference group: a Verifier's own list of tasks says so.
func TestSubstituteInTheListIsShownAsAReference(t *testing.T) {
	f := newV1C3Fixture(t)
	f.references(t, 5)
	f.sampleAndLock(t)
	for _, operator := range v1PanelSubstitutes(f.panel(t)) {
		response, err := NewQueryServerImpl(f.keeper).V1VerifierTasks(f.ctx, &types.QueryV1VerifierTasksRequest{Verifier: operator})
		require.NoError(t, err)
		require.Len(t, response.Tasks, 1)
		require.True(t, response.Tasks[0].IsReference)
		require.False(t, response.Tasks[0].Seated)
	}
}

// A task drawn without any beacon, or without a pool snapshot, gets a panel like any
// other.
func TestPanelWithoutABeaconOrASnapshot(t *testing.T) {
	f := newV1C3Fixture(t)
	f.references(t, 5)
	f.dispatch(t, 5)
	require.NoError(t, f.keeper.V1C3.PoolSnapshot.Clear(f.ctx, nil))
	f.verifiedReceipt(t, 10)
	f.quietBlocks(t, 10, 12+types.RecommendedMaxVRFWaitBlocks)
	require.True(t, f.meta(t).ForcedNoBeacon)
	panel := f.panel(t)
	require.Equal(t, types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_MATERIAL, panel.Stage)
	require.Len(t, panel.PrimaryVerifiers, 3)
	require.Len(t, v1PanelSubstitutes(panel), 2)
}

// ---- the wait for seats ------------------------------------------------------------

func TestTaskWaitsForSeats(t *testing.T) {
	f := newV1C3Fixture(t)
	f.references(t, 5)
	busy := []string{c3Addr(0xe1), c3Addr(0xe2), c3Addr(0xe3)}
	f.take(t, 1, busy...)
	f.dispatch(t, 5)
	f.sample(t)
	panel := f.panel(t)
	require.Equal(t, stageAwaitingSeats, panel.Stage)
	require.Zero(t, panel.NextDueHeight, "its time runs from the lock of the material")
	require.Equal(t, uint64(1), f.backlog(t).RefArbInflight)

	f.compareLogprob()
	require.Equal(t, applied, f.attest(t, 15, 0xa1, false))
	deadline := 15 + f.v1Params.Verification.ReferenceWindowBlocks
	require.Equal(t, deadline, f.panel(t).NextDueHeight)
	f.quietBlocks(t, 15, deadline-1)
	require.Equal(t, stageAwaitingSeats, f.panel(t).Stage)
	require.Equal(t, uint64(1), f.backlog(t).RefArbInflight, "it is counted once")

	f.take(t, -1, busy[0])
	require.Empty(t, f.step(t, deadline))
	panel = f.panel(t)
	require.Equal(t, stageVerifying, panel.Stage)
	require.Equal(t, deadline+f.v1Params.Verification.VerifyWindowBlocks, panel.VerifyDeadlineHeight)
	require.Zero(t, f.backlog(t).RefArbInflight)
	f.take(t, -1, busy[1:]...)
	seats := append(slices.Clone(panel.PrimaryVerifiers), v1PanelSubstitutes(panel)...)
	run := f.play(t, deadline+1, seatPass, seatHard, seatSilent, seatPass)
	require.Equal(t, concludedPass, f.meta(t).Conclusion)
	require.Equal(t, 1, run.woken)
	f.requirePanelGone(t, seats...)
	f.requireC2Conserved(t)
}

func TestTaskWithoutSeatsInTimeEndsUnverified(t *testing.T) {
	f := newV1C3Fixture(t)
	f.references(t, 2)
	f.sampleAndLock(t)
	deadline := f.panel(t).NextDueHeight
	require.Equal(t, 15+f.v1Params.Verification.ReferenceWindowBlocks, deadline)
	run := f.play(t, 16)
	require.Equal(t, deadline, run.height)
	require.Equal(t, concludedUnverified, f.meta(t).Conclusion)
	f.requireUnresolved(t, run, panelNoSeats, 0)
	f.requirePanelGone(t, c3Addr(0xe1), c3Addr(0xe2))
	f.requireC2Conserved(t)
}

// Seats go to the task that waited longest, and a queue longer than one block draws
// loses nobody.
func TestTasksWaitInTheOrderTheyWereSampled(t *testing.T) {
	f := &rcFixture{v1C3Fixture: newV1C3Fixture(t)}
	f.references(t, 3)
	f.origin = f.taskID
	f.take(t, 1, c3Addr(0xe1))
	f.dispatch(t, 5)
	const tasks = types.V1PanelAssignPerBlock + 8
	for i := range tasks {
		f.cloneOrder(t, rcOrderID(i))
	}
	for i, id := range f.orders {
		f.on(id, func() {
			meta := f.meta(t)
			meta.Sampled, meta.AnchorHeight, meta.DrawHeight, meta.DrawSeed = true, 10, uint64(100-i), c3Seed(i)
			require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, f.taskKey, meta))
			require.NoError(t, f.keeper.v1PanelOnSampled(f.at(int64(100-i)), meta))
		})
	}
	waiting := func() (out [][]byte) {
		for _, id := range f.orders {
			f.on(id, func() {
				if f.panel(t).Stage == stageAwaitingSeats {
					out = append(out, id)
				}
			})
		}
		return out
	}
	require.NoError(t, f.keeper.v1RunAssignQueue(f.at(101), 101))
	require.Len(t, waiting(), tasks)
	require.Equal(t, uint64(tasks), f.backlog(t).RefArbInflight)

	f.take(t, -1, c3Addr(0xe1))
	// Each reference Verifier has 8 slots, so 8 panels of three are drawn.
	require.NoError(t, f.keeper.v1RunAssignQueue(f.at(102), 102))
	require.Equal(t, f.orders[:tasks-8], waiting(), "the eight sampled first have their seats")
	require.Equal(t, uint64(tasks-8), f.backlog(t).RefArbInflight)
}

// A long line of tasks of one (model, environment class) takes nothing from another: its
// task has seats in the first block in which enough are free.
func TestOnePairDoesNotKeepAnotherFromItsSeats(t *testing.T) {
	const other = "other-env"
	f := &rcFixture{v1C3Fixture: newV1C3Fixture(t)}
	reference := func(tag byte, env string) {
		f.c3.capable[c3Addr(tag)] = true
		_, err := f.server.SetReferenceVerifiers(f.at(4), &types.MsgSetReferenceVerifiers{Authority: f.authority, Entries: []types.ReferenceVerifierEntry{{
			OperatorAddress: c3Addr(tag), Active: true, ModelIds: [][]byte{f.modelID}, EnvClassIds: []string{env},
		}}})
		require.NoError(t, err)
	}
	f.references(t, 2)
	reference(0xe5, other)
	reference(0xe6, other)
	f.origin = f.taskID
	f.dispatch(t, 5)
	const tasks = types.V1PanelQueuePerBlock + 44
	for i := range tasks + 1 {
		id := rcOrderID(i)
		id[1] = byte(i >> 8)
		f.cloneOrder(t, id)
	}
	for i, id := range f.orders {
		f.on(id, func() {
			if i == tasks {
				frozen, err := f.keeper.V1C3.TaskEnv.Get(f.ctx, f.taskKey)
				require.NoError(t, err)
				frozen.EnvClassId = other
				require.NoError(t, f.keeper.V1C3.TaskEnv.Set(f.ctx, f.taskKey, frozen))
			}
			meta := f.meta(t)
			meta.Sampled, meta.AnchorHeight, meta.DrawHeight, meta.DrawSeed = true, 10, 11, c3Seed(i)
			require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, f.taskKey, meta))
			require.NoError(t, f.keeper.v1PanelOnSampled(f.at(11), meta))
		})
	}
	stage := func(i int) (out types.V1PanelStageV1) {
		f.on(f.orders[i], func() { out = f.panel(t).Stage })
		return out
	}
	for height := uint64(12); height < 20; height++ {
		require.NoError(t, f.keeper.v1RunAssignQueue(f.at(int64(height)), height))
		require.Equal(t, stageAwaitingSeats, stage(tasks))
	}
	reference(0xe7, other)
	require.NoError(t, f.keeper.v1RunAssignQueue(f.at(20), 20))
	require.NotEqual(t, stageAwaitingSeats, stage(tasks))
	require.Equal(t, stageAwaitingSeats, stage(0))
	require.Equal(t, stageAwaitingSeats, stage(tasks-1))

	// More pairs than one block can draw: each has its turn.
	pairs, err := f.keeper.v1QueuedPairs(f.ctx, 20)
	require.NoError(t, err)
	require.Len(t, pairs, 1)
	const many = 5
	for i := range many {
		require.NoError(t, f.keeper.V1C3.AssignQueue.Set(f.ctx, types.NewV1PanelQueueKey(types.V1PanelAssignmentState{
			TaskId: bytes32(byte(i + 1)), ModelId: bytes32(byte(i + 1)), RequiredEnvClassId: c3Env, SampledHeight: 20,
		})))
	}
	first := map[string]bool{}
	for height := uint64(20); height < 80; height++ {
		pairs, err := f.keeper.v1QueuedPairs(f.ctx, height)
		require.NoError(t, err)
		require.Len(t, pairs, many+1)
		seen := map[string]bool{}
		for _, pair := range pairs {
			seen[string(pair.id)] = true
		}
		require.Len(t, seen, many+1)
		first[string(pairs[0].id)] = true
	}
	require.Len(t, first, many+1, "every pair is the first one in some block")
}

// Tasks held up for want of seats pause new dispatches of the pair, and the pause is
// lifted when they get them.
func TestWaitingTasksPauseTheirPair(t *testing.T) {
	f := newV1C3Fixture(t)
	f.references(t, 2)
	params := f.v1Params
	params.Verification.MinRefBacklogPauseFloor = 2
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
	line, _, err := f.keeper.v1PauseLine(f.ctx, f.modelID, c3Env, params)
	require.NoError(t, err)
	f.dispatch(t, 5)
	for range line - 1 {
		require.NoError(t, f.keeper.v1BacklogReferenceEnter(f.ctx, f.modelID, c3Env, params, 6))
	}
	require.False(t, f.backlog(t).PausedNewDispatch)
	f.sample(t)
	require.True(t, f.backlog(t).PausedNewDispatch)
	backlog := f.backlog(t)
	backlog.RefArbInflight = 1
	require.NoError(t, f.keeper.v1SetBacklog(f.ctx, backlog))
	f.addReference(t, c3Addr(0xe3))
	backlog = f.backlog(t)
	backlog.PausedNewDispatch = true
	require.NoError(t, f.keeper.v1SetBacklog(f.ctx, backlog))
	f.step(t, 14)
	require.Len(t, f.panel(t).PrimaryVerifiers, 3)
	require.False(t, f.backlog(t).PausedNewDispatch)
	require.Zero(t, f.backlog(t).RefArbInflight)
}

// ---- votes on the material ---------------------------------------------------------

func TestInvalidMaterialIsAVoteAgainst(t *testing.T) {
	for _, tc := range []struct {
		acts  []string
		want  types.AuditConclusionV1
		woken int
	}{
		{[]string{seatInvalid, seatPass, seatPass}, concludedPass, 0},
		{[]string{seatInvalid, seatPass, seatHard}, concludedReject, 0},
		{[]string{seatInvalid, seatGray, seatPass}, concludedGray, 0},
		{[]string{seatInvalid, seatInvalid, seatPass}, concludedReject, 0},
		{[]string{seatInvalid, seatInvalid, seatInvalid}, concludedReject, 0},
		{[]string{seatInvalid, seatInvalid, seatSilent}, concludedReject, 0},
		{[]string{seatInvalid, seatPass, seatSilent, seatInvalid}, concludedReject, 1},
		{[]string{seatInvalid, seatPass, seatSilent, seatPass}, concludedPass, 1},
		{[]string{seatInvalid, seatPass, seatAbsent, seatPass}, concludedPass, 1},
	} {
		for _, byWorker := range []bool{false, true} {
			t.Run(fmt.Sprint(tc.acts, byWorker), func(t *testing.T) {
				f := newV1C3Fixture(t)
				f.shortWindows(t)
				if byWorker {
					f.workerRule(t)
				}
				f.references(t, 5)
				f.sampleAndLock(t)
				panel := f.panel(t)
				seats := append(slices.Clone(panel.PrimaryVerifiers), v1PanelSubstitutes(panel)...)
				run := f.play(t, 20, tc.acts...)
				require.Equal(t, tc.want, f.meta(t).Conclusion)
				require.Equal(t, tc.woken, run.woken)
				require.Empty(t, run.unresolved)
				if tc.acts[0] == seatInvalid && tc.acts[1] == seatInvalid && tc.acts[2] == seatInvalid {
					require.Equal(t, uint64(20), run.height, "nothing is left to reveal: it ends in the same block")
				}
				for _, seat := range seats {
					require.Equal(t, run.earns(seat, tc.want), cf1Owed(t, f, seat) != 0, seat)
				}
				require.Empty(t, f.standing(t, seats[0]).MissedPeriods_30D)
				require.Empty(t, f.penalties(t))
				require.Zero(t, f.pbRows(t))
				f.requirePanelGone(t, seats...)
				f.requireC2Conserved(t)
			})
		}
	}
}

// One seat alone found the material invalid and there is no majority: the user is
// refunded, and nobody is paid or charged.
func TestOneInvalidMaterialVoteWithoutAMajorityRefunds(t *testing.T) {
	f := newWorkerRuleFixture(t)
	f.shortWindows(t)
	f.references(t, 5)
	f.sampleAndLock(t)
	panel := f.panel(t)
	seats := append(slices.Clone(panel.PrimaryVerifiers), v1PanelSubstitutes(panel)...)
	run := f.play(t, 20, seatInvalid, seatPass, seatSilent)
	f.requireUnresolved(t, run, panelNoMajority, 2)
	f.requireRefunded(t, whyUnconfirmed, seats...)
	f.requirePanelGone(t, seats...)
}

// The seat of an independent Verifier that voted on the material is not vacated at the
// commit deadline.
func TestInvalidMaterialVoteIsNoMiss(t *testing.T) {
	f := newV1C3Fixture(t)
	primaries := pbPurePanel(t, f)
	f.mustReport(t, 20, pbEvidence, primaries[0])
	require.Zero(t, f.inflight(t, primaries[0]), "its work is done")
	require.Error(t, f.commit(t, primaries[0], c3Pass(), 21), "it has voted")
	require.NoError(t, f.commit(t, primaries[1], c3Pass(), 21))
	f.quietBlocks(t, 22, f.panel(t).PrimaryCommitDeadlineHeight)
	panel := f.panel(t)
	require.Equal(t, primaries[0], panel.SeatOccupants[0])
	require.NotEqual(t, primaries[2], panel.SeatOccupants[2])
	require.Empty(t, f.standing(t, primaries[0]).MissedPeriods_30D)
	require.Len(t, f.standing(t, primaries[2]).MissedPeriods_30D, 1)
}

// A re-upload replaces the material the vote was about: the seat votes again.
func TestReuploadClearsAVoteOnTheMaterial(t *testing.T) {
	f := newV1C3Fixture(t)
	primaries := pbPurePanel(t, f)
	f.mustReport(t, 20, pbEvidence, primaries[0])
	f.mustReport(t, 21, pbUnavailable, primaries[1])
	require.NoError(t, f.pbRule(22, f.builders[0], primaries[1], pbReupload))
	require.Equal(t, applied, f.attest(t, 25, 0xa2, true))
	vote := votesOf(t, f)[primaries[0]]
	require.False(t, vote.Revealed)
	require.Equal(t, types.V1SampleVerdictV1_V1_SAMPLE_VERDICT_V1_UNSPECIFIED, vote.SampleVerdict)
	require.Equal(t, uint64(1), f.inflight(t, primaries[0]))
	for _, seat := range primaries {
		require.NoError(t, f.commit(t, seat, c3Pass(), 26))
	}
	for _, seat := range primaries {
		require.NoError(t, f.reveal(t, seat, c3Pass(), 27))
	}
	require.Equal(t, concludedPass, f.meta(t).Conclusion)
	f.requirePanelGone(t, primaries...)
}

// ---- an order whose billing quantity is in dispute ----------------------------------

func TestUnresolvedOrderWithADisputedQuantity(t *testing.T) {
	for _, attested := range []bool{true, false} {
		f := newWorkerRuleFixture(t)
		f.references(t, 2)
		f.seedPriorReceipt(t, 0, types.RecommendedDefaultFloorTierAmount)
		f.dispatch(t, 5)
		anchor := uint64(10)
		if attested {
			result := f.fastReceipt(t, 10, types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_PENDING, false, v1BillingAttested)
			require.Equal(t, applied, result.Status)
		} else {
			f.slowReceipt(t, 10)
			f.quietBlocks(t, 10, 29)
			anchor = 30
		}
		f.drawWith(t, anchor, types.RecommendedTier3AuditRateBps, false)
		require.Equal(t, types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_BILLING_PENDING, f.meta(t).TriggerKind)
		require.Equal(t, attested, f.meta(t).HasBuilderAttestation)
		require.Equal(t, applied, f.attest(t, anchor+5, 0xa1, false))
		run := f.play(t, anchor+6)
		f.requireUnresolved(t, run, panelNoSeats, 0)
		if attested {
			require.Equal(t, concludedUnverified, f.meta(t).Conclusion)
			require.Equal(t, v1BillingAttested, f.meta(t).SettledUnits, "the smaller of the two figures")
			f.requireConserved(t)
		} else {
			f.requireRefunded(t, types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_BILLING_DISPUTED)
		}
	}
}

// disputedPanel is a panel of an order that is paid for the quantity the audit measures,
// with or without a figure of a Task Builder.
func disputedPanel(t *testing.T, attested bool) *v1C3Fixture {
	t.Helper()
	f := newWorkerRuleFixture(t)
	f.shortWindows(t)
	f.references(t, 5)
	config := f.st.configs[string(f.modelID)]
	config.DeviationConfig = &hubtypes.VerifierDeviationConfigV1{TolMeanLogprobDiffFp_1E6: 50_000, TolVerifiedBillingUnits: 2}
	f.st.configs[string(f.modelID)] = config
	f.seedPriorReceipt(t, 0, types.RecommendedDefaultFloorTierAmount)
	f.dispatch(t, 5)
	anchor := uint64(10)
	if attested {
		result := f.fastReceipt(t, 10, types.BillingCheckStatusV1_BILLING_CHECK_STATUS_V1_PENDING, false, v1BillingAttested)
		require.Equal(t, applied, result.Status)
	} else {
		f.slowReceipt(t, 10)
		f.quietBlocks(t, 10, 29)
		anchor = 30
	}
	f.drawWith(t, anchor, types.RecommendedTier3AuditRateBps, false)
	require.Equal(t, types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_BILLING_PENDING, f.meta(t).TriggerKind)
	f.compareLogprob()
	require.Equal(t, applied, f.attest(t, anchor+5, 0xa1, false))
	return f
}

// Two votes have to agree on the quantity an order is paid for. If they do not, the
// substitute is asked, and if that settles nothing the order ends unresolved.
func TestVotesHaveToAgreeOnTheBilledQuantity(t *testing.T) {
	for _, tc := range []struct {
		acts  []string
		want  types.AuditConclusionV1
		units uint64
		woken int
		votes int // of an unresolved panel
	}{
		{[]string{seatUnits(10), seatUnits(9), seatUnits(0)}, concludedPass, 9, 0, 0},
		{[]string{seatUnits(10), seatUnits(8), seatUnits(9)}, concludedPass, 8, 0, 0},
		{[]string{seatUnits(10), seatUnits(10), seatHard}, concludedPass, 10, 0, 0},
		// Three votes that do not agree: a fourth is asked for, and no fifth.
		{[]string{seatUnits(10), seatUnits(0), seatHard, seatUnits(9)}, concludedPass, 9, 1, 0},
		{[]string{seatUnits(10), seatUnits(0), seatUnits(5), seatUnits(4)}, concludedPass, 4, 1, 0},
		{[]string{seatUnits(6), seatUnits(8), seatUnits(10), seatUnits(10)}, concludedPass, 8, 1, 0},
		{[]string{seatUnits(6), seatUnits(8), seatUnits(10), seatUnits(8)}, concludedUnverified, 0, 1, 4},
		{[]string{seatUnits(10), seatUnits(0), seatHard, seatHard, seatUnits(10)}, concludedUnverified, 0, 1, 4},
		{[]string{seatUnits(10), seatUnits(0), seatHard, seatUnits(5), seatUnits(10)}, concludedUnverified, 0, 1, 4},
		{[]string{seatUnits(10), seatUnits(0), seatHard, seatAbsent, seatUnits(10)}, concludedUnverified, 0, 1, 3},
		// The third seat is empty.
		{[]string{seatUnits(10), seatUnits(0), seatSilent, seatUnits(10)}, concludedPass, 10, 1, 0},
		{[]string{seatUnits(10), seatUnits(0), seatSilent, seatAbsent, seatUnits(10)}, concludedUnverified, 0, 1, 2},
	} {
		for _, attested := range []bool{true, false} {
			t.Run(fmt.Sprint(tc.acts, attested), func(t *testing.T) {
				f := disputedPanel(t, attested)
				panel := f.panel(t)
				seats := append(slices.Clone(panel.PrimaryVerifiers), v1PanelSubstitutes(panel)...)
				run := f.play(t, 36, tc.acts...)
				require.Equal(t, tc.woken, run.woken)
				switch {
				case tc.votes == 0:
					require.Equal(t, tc.want, f.meta(t).Conclusion)
					require.Equal(t, tc.units, f.meta(t).SettledUnits)
					require.Empty(t, run.unresolved)
				case attested:
					f.requireUnresolved(t, run, panelNoMajority, tc.votes)
					require.Equal(t, concludedUnverified, f.meta(t).Conclusion)
					require.Equal(t, v1BillingAttested, f.meta(t).SettledUnits, "the smaller of the two figures")
				default:
					f.requireUnresolved(t, run, panelNoMajority, tc.votes)
					f.requireRefunded(t, types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_BILLING_DISPUTED)
				}
				require.Empty(t, f.penalties(t))
				require.Empty(t, f.standing(t, seats[0]).MissedPeriods_30D)
				f.requirePanelGone(t, seats...)
				f.requireConserved(t)
			})
		}
	}
}

// ---- what each end costs --------------------------------------------------------------

type panelOrder int

const (
	orderPlain      panelOrder = iota // paid for its receipt
	orderAttested                     // paid for the measured quantity, a Task Builder gave a figure
	orderUnattested                   // the same without a figure
)

// Every way the votes of a panel can end, and what the user, the Worker and the seats
// get. The receipt is for ten units, and the Task Builder's figure is eight.
func TestWhatEachEndOfAPanelPays(t *testing.T) {
	const (
		unavailable = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE
		disputed    = types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_BILLING_DISPUTED
	)
	for _, tc := range []struct {
		name  string
		order panelOrder
		acts  []string
		want  types.AuditConclusionV1
		why   types.V1MaterialUnavailableReasonV1
		// units is what the user pays for and the Worker gets, zero for a refund in full.
		units     uint64
		fee       bool  // the user pays the verification fee
		paid      []int // the seats that are paid: the first panel is 0 to 2, its substitute 3
		votes     int   // of an unresolved panel
		escalates bool  // more orders of the Worker are audited
	}{
		{name: "all for it", acts: []string{seatPass, seatPass, seatPass}, want: concludedPass, units: 10, fee: true, paid: []int{0, 1, 2}},
		{name: "passed", acts: []string{seatPass, seatPass, seatHard}, want: concludedPass, units: 10, fee: true, paid: []int{0, 1}},
		{name: "passed by two votes", acts: []string{seatPass, seatPass, seatSilent}, want: concludedPass, units: 10, fee: true, paid: []int{0, 1}},
		{name: "passed, one found the material invalid", acts: []string{seatInvalid, seatPass, seatPass}, want: concludedPass, units: 10, fee: true, paid: []int{1, 2}},
		{name: "gray", acts: []string{seatGray, seatHard, seatPass}, want: concludedGray, paid: []int{0, 1}},
		{name: "rejected", acts: []string{seatHard, seatHard, seatPass}, want: concludedReject, paid: []int{0, 1}, escalates: true},
		{name: "rejected, one gray", acts: []string{seatHard, seatGray, seatHard}, want: concludedReject, paid: []int{0, 1, 2}, escalates: true},
		{name: "rejected on the material", acts: []string{seatInvalid, seatInvalid, seatPass}, want: concludedReject, paid: []int{0, 1}, escalates: true},
		{name: "the substitute decides for it", acts: []string{seatPass, seatHard, seatSilent, seatPass}, want: concludedPass, units: 10, fee: true, paid: []int{0, 3}},
		{name: "the substitute decides against it", acts: []string{seatPass, seatHard, seatSilent, seatHard}, want: concludedReject, paid: []int{1, 3}, escalates: true},
		{name: "one to one, no substitute", acts: []string{seatPass, seatHard, seatSilent}, want: concludedUnverified, units: 10, votes: 2},
		{name: "one vote, the substitute differs", acts: []string{seatPass, seatSilent, seatSilent, seatHard}, want: concludedUnverified, units: 10, votes: 2},
		{name: "no vote", acts: []string{seatAbsent, seatAbsent, seatAbsent}, want: concludedUnverified, units: 10},
		{name: "no majority, material invalid", acts: []string{seatPass, seatInvalid, seatSilent}, want: unavailable, why: whyUnconfirmed, votes: 2},

		{name: "three agree on the quantity", order: orderAttested, acts: []string{seatUnits(10), seatUnits(9), seatUnits(8)}, want: concludedPass, units: 8, fee: true, paid: []int{0, 1, 2}},
		{name: "the substitute agrees with one", order: orderAttested, acts: []string{seatUnits(10), seatUnits(0), seatHard, seatUnits(9)}, want: concludedPass, units: 9, fee: true, paid: []int{0, 3}},
		{name: "the same without a figure", order: orderUnattested, acts: []string{seatUnits(10), seatUnits(0), seatHard, seatUnits(9)}, want: concludedPass, units: 9, fee: true, paid: []int{0, 3}},
		{name: "the substitute agrees with the last", order: orderAttested, acts: []string{seatUnits(10), seatUnits(0), seatUnits(5), seatUnits(4)}, want: concludedPass, units: 4, fee: true, paid: []int{2, 3}},
		{name: "the substitute makes one group larger", order: orderAttested, acts: []string{seatUnits(6), seatUnits(8), seatUnits(10), seatUnits(10)}, want: concludedPass, units: 8, fee: true, paid: []int{1, 2, 3}},
		{name: "agreed on nothing to bill", order: orderAttested, acts: []string{seatUnits(0), seatUnits(0), seatUnits(10)}, want: concludedPass, paid: []int{0, 1}},
		{name: "disputed and rejected", order: orderAttested, acts: []string{seatUnits(10), seatHard, seatHard}, want: concludedReject, paid: []int{1, 2}, escalates: true},
		{name: "three do not agree", order: orderAttested, acts: []string{seatUnits(10), seatUnits(0), seatHard}, want: concludedUnverified, units: 8, votes: 3},
		{name: "two and two", order: orderAttested, acts: []string{seatUnits(10), seatUnits(0), seatHard, seatHard}, want: concludedUnverified, units: 8, votes: 4},
		{name: "four do not agree", order: orderAttested, acts: []string{seatUnits(10), seatUnits(0), seatHard, seatUnits(5)}, want: concludedUnverified, units: 8, votes: 4},
		{name: "three do not agree, no figure", order: orderUnattested, acts: []string{seatUnits(10), seatUnits(0), seatHard}, want: unavailable, why: disputed, votes: 3},
		{name: "two and two, no figure", order: orderUnattested, acts: []string{seatUnits(10), seatUnits(0), seatHard, seatHard}, want: unavailable, why: disputed, votes: 4},
		{name: "four do not agree, no figure", order: orderUnattested, acts: []string{seatUnits(10), seatUnits(0), seatHard, seatUnits(5)}, want: unavailable, why: disputed, votes: 4},
		{name: "three do not agree, material invalid", order: orderAttested, acts: []string{seatUnits(10), seatUnits(0), seatInvalid}, want: unavailable, why: whyUnconfirmed, votes: 3},
		{name: "two and two, material invalid", order: orderAttested, acts: []string{seatUnits(10), seatUnits(0), seatInvalid, seatHard}, want: unavailable, why: whyUnconfirmed, votes: 4},
		{name: "four do not agree, material invalid", order: orderAttested, acts: []string{seatUnits(10), seatUnits(0), seatInvalid, seatUnits(5)}, want: unavailable, why: whyUnconfirmed, votes: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var f *v1C3Fixture
			height := uint64(36)
			if tc.order == orderPlain {
				f, height = newWorkerRuleFixture(t), 20
				f.shortWindows(t)
				f.references(t, 5)
				f.sampleAndLock(t)
			} else {
				f = disputedPanel(t, tc.order == orderAttested)
			}
			seats := everySeat(f.panel(t))
			slot, _, err := f.keeper.v1PanelFees(f.ctx, f.panel(t))
			require.NoError(t, err)
			run := f.play(t, height, tc.acts...)

			require.Equal(t, tc.want, f.meta(t).Conclusion, f.meta(t).Conclusion.String())
			require.Equal(t, tc.why, f.meta(t).UnavailableReason)
			if tc.want == concludedUnverified || tc.want == unavailable {
				f.requireUnresolved(t, run, panelNoMajority, tc.votes)
			} else {
				require.Empty(t, run.unresolved)
			}

			settlement, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
			require.NoError(t, err)
			gross := tc.units * v1Gross / 10
			fee := gross / 4
			worker := gross - gross/20
			user := gross + gross/100 + gross*2/100
			waived := fee
			if tc.fee {
				user, waived = user+fee, 0
			}
			require.Equal(t, user, v1Reserved-mustAmount(settlement.RefundAmount), "what the user pays")
			require.Equal(t, shared.NewAmount(worker), settlement.WorkerNet)
			f.requireVerifyFee(t, settlement, tc.fee, waived > 0, fee)

			for i, seat := range seats {
				want := uint64(0)
				if slices.Contains(tc.paid, i) {
					want = slot - slot/20
				}
				require.Equal(t, want, cf1Owed(t, f, seat), "seat %d", i)
			}
			// What the pool pays: a third of the panel fee for each, three at most.
			subsidy, err := f.keeper.V1C2.AuditSubsidy.Get(f.ctx, collections.Join(f.workerKey(t), f.meta(t).DispatchPeriod))
			if cost := uint64(len(tc.paid)) * slot; cost == 0 {
				require.True(t, errIsNotFound(err))
			} else {
				require.NoError(t, err)
				if tc.fee {
					cost -= fee
				}
				require.Equal(t, shared.NewAmount(cost), subsidy.PoolSubsidyPaid)
			}
			_, escalated, err := f.keeper.v1Escalation(f.ctx, f.workerKey(t))
			require.NoError(t, err)
			require.Equal(t, tc.escalates, escalated, "only a rejection has more orders of the Worker audited")
			require.Empty(t, f.pendingEffects(t))
			require.Empty(t, f.penalties(t), "no seat is charged for its vote")
			f.requirePanelGone(t, seats...)
			f.requireConserved(t)
		})
	}
}

// ---- genesis ----------------------------------------------------------------------

// A panel exported in a supplementary round, with a vote on the material, and a task
// exported while it waits for seats go on after the import.
func TestSupplementaryRoundGenesisRoundTrip(t *testing.T) {
	reimport := func(f *v1C3Fixture) {
		t.Helper()
		var exported, again types.GenesisState
		require.NoError(t, f.keeper.exportV1C3Genesis(f.ctx, &exported))
		require.NoError(t, types.ValidateV1C3Genesis(*exported.V1Consequences.V1Panel))
		index := indexesOfPanels(t, f)
		require.NotEmpty(t, index)
		c3 := f.keeper.V1C3
		require.NoError(t, c3.Panel.Clear(f.ctx, nil))
		require.NoError(t, c3.Vote.Clear(f.ctx, nil))
		require.NoError(t, c3.VerifierTaskIdx.Clear(f.ctx, nil))
		require.NoError(t, c3.PanelDue.Clear(f.ctx, nil))
		require.NoError(t, c3.AssignQueue.Clear(f.ctx, nil))
		require.NoError(t, c3.Inflight.Clear(f.ctx, nil))
		require.NoError(t, f.keeper.initV1C3Genesis(f.ctx, exported))
		require.Equal(t, index, indexesOfPanels(t, f))
		require.NoError(t, f.keeper.exportV1C3Genesis(f.ctx, &again))
		require.Equal(t, exported.V1Consequences.V1Panel, again.V1Consequences.V1Panel)
	}

	f := newV1C3Fixture(t)
	f.references(t, 5)
	f.sampleAndLock(t)
	panel := f.panel(t)
	seats := append(slices.Clone(panel.PrimaryVerifiers), v1PanelSubstitutes(panel)...)
	f.mustReport(t, 20, pbEvidence, seats[0])
	require.NoError(t, f.commit(t, seats[1], c3Pass(), 20))
	require.NoError(t, f.commit(t, seats[2], c3Pass(), 20))
	require.NoError(t, f.reveal(t, seats[1], c3Pass(), 21))
	f.quietBlocks(t, 22, panel.VerifyDeadlineHeight)
	require.True(t, v1PanelSupplementing(f.panel(t)))
	reimport(f)
	run := f.play(t, panel.VerifyDeadlineHeight+1, seatInvalid, seatPass, seatSilent, seatPass)
	require.Equal(t, 1, run.woken)
	require.Equal(t, concludedPass, f.meta(t).Conclusion)
	f.requirePanelGone(t, seats...)

	// Three votes that do not agree on the quantity, and a substitute at work.
	h := disputedPanel(t, true)
	panel = h.panel(t)
	seats = append(slices.Clone(panel.PrimaryVerifiers), v1PanelSubstitutes(panel)...)
	acts := []string{seatUnits(10), seatUnits(0), seatHard}
	for i, act := range acts {
		require.NoError(t, h.commit(t, seats[i], seatResult(act), 36))
	}
	for i, act := range acts {
		require.NoError(t, h.reveal(t, seats[i], seatResult(act), 37))
	}
	require.True(t, v1PanelSupplementing(h.panel(t)))
	require.Contains(t, h.panel(t).SeatOccupants, seats[3])
	reimport(h)
	run = h.play(t, 38, append(acts, seatUnits(10))...)
	require.Equal(t, concludedPass, h.meta(t).Conclusion)
	require.Equal(t, uint64(10), h.meta(t).SettledUnits)
	h.requirePanelGone(t, seats...)

	g := newV1C3Fixture(t)
	g.references(t, 2)
	g.sampleAndLock(t)
	reimport(g)
	g.addReference(t, c3Addr(0xe3))
	g.step(t, 20)
	require.Equal(t, stageVerifying, g.panel(t).Stage)
	require.Zero(t, g.backlog(t).RefArbInflight)
}

// indexesOfPanels lists the rows the panels' genesis does not carry: the obligations,
// the deadlines, the queue and the slots in use.
func indexesOfPanels(t *testing.T, f *v1C3Fixture) []string {
	t.Helper()
	var out []string
	c3 := f.keeper.V1C3
	require.NoError(t, c3.VerifierTaskIdx.Walk(f.ctx, nil, func(key collections.Pair[types.AddrKey, types.Hash32Key]) (bool, error) {
		out = append(out, fmt.Sprintf("task %x %x", key.K1(), key.K2()))
		return false, nil
	}))
	require.NoError(t, c3.PanelDue.Walk(f.ctx, nil, func(key types.DeadlineIndexKey) (bool, error) {
		out = append(out, fmt.Sprintf("due %d %x", key.K1(), key.K2()))
		return false, nil
	}))
	require.NoError(t, c3.AssignQueue.Walk(f.ctx, nil, func(key types.V1PanelQueueKey) (bool, error) {
		out = append(out, fmt.Sprintf("queue %x %d %x", key.K1(), key.K2(), key.K3()))
		return false, nil
	}))
	require.NoError(t, c3.Inflight.Walk(f.ctx, nil, func(key types.AddrKey, n uint64) (bool, error) {
		if n != 0 {
			out = append(out, fmt.Sprintf("slots %x %d", key, n))
		}
		return false, nil
	}))
	return out
}
