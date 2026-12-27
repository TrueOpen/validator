package keeper

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"testing"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	secp "github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/wire/dispatch"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

const (
	walkTimeout  = types.DispatchAttemptOutcomeV1_DISPATCH_ATTEMPT_OUTCOME_V1_TIMEOUT
	walkVoided   = types.DispatchAttemptOutcomeV1_DISPATCH_ATTEMPT_OUTCOME_V1_VOIDED
	walkAccepted = types.DispatchAttemptOutcomeV1_DISPATCH_ATTEMPT_OUTCOME_V1_ACCEPTED
)

// setWalkHeight changes the current parameters without a new parameter version,
// as if the height had been set long ago.
func (f *dispatchFixture) setWalkHeight(t *testing.T, height uint64) {
	t.Helper()
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Dispatch.FullWalkHeight = height
	require.NoError(t, f.keeper.Params.Set(f.ctx, params))
}

type walkAsk struct {
	rank    uint32
	outcome types.DispatchAttemptOutcomeV1
}

// walkedEntry is an entry whose earlier rounds asked the given ranks and whose
// winner was asked at rank 0 of the last round.
func walkedEntry(t *testing.T, f *dispatchFixture, sequence uint64, rule uint32, earlier ...[]walkAsk) *types.DispatchEntryV1 {
	t.Helper()
	entry := f.entry(t, f.signedOrder(t, sequence, f.delegateKey), f.hub.builders[0])
	winner := entry.Record.Rounds[0]
	var rounds []*types.DispatchRoundV1
	n := byte(0)
	for i, asks := range earlier {
		round := &types.DispatchRoundV1{DispatchRound: uint32(i), HandraiseRootDigest: bytes32(0x51), RosterHash: bytes32(0x52)}
		for _, ask := range asks {
			n++
			a := &types.DispatchAttemptV1{DispatchTicketHash: bytes32(0x80 + n + byte(sequence)*32), Rank: ask.rank, Outcome: ask.outcome, RejectDigestOrZero32: make([]byte, 32),
				Member: &types.CandidateMemberRefV1{CandidatePoolSnapshotId: bytes.Clone(f.hub.pool.SnapshotId), Slot: 10 + ask.rank, SlotVersion: 1, OperatorAddress: f.hub.builders[1]}}
			if ask.outcome == walkTimeout {
				a.TimeoutTierOrZero = 1
			}
			round.Attempts = append(round.Attempts, a)
		}
		rounds = append(rounds, round)
	}
	winner.DispatchRound, entry.WinnerTicket.DispatchRound = uint32(len(earlier)), uint32(len(earlier))
	entry.Record.Rounds = append(rounds, winner)
	entry.Record.WalkRule = rule
	f.resignEntry(t, entry)
	return entry
}

func TestWalkBackRecordIsStoredExportedAndImported(t *testing.T) {
	f := newDispatchFixture(t)
	f.setWalkHeight(t, 1)
	entry := walkedEntry(t, f, 0, dispatchWalkFromStart, []walkAsk{{2, walkTimeout}, {3, walkVoided}}, []walkAsk{{1, walkTimeout}})
	f.record(t, entry)
	stored, err := f.keeper.readDispatchRecord(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	var ranks []uint32
	for _, round := range stored.Rounds {
		for _, a := range round.Attempts {
			ranks = append(ranks, a.Rank)
		}
	}
	require.Equal(t, []uint32{2, 3, 1, 0}, ranks)
	genesis := exportDispatchFixtureGenesis(t, f)
	require.Len(t, genesis.DispatchRecords, 1)
	require.NoError(t, types.ValidateDispatchRecord(genesis.DispatchRecords[0]))
	other := newDispatchFixture(t)
	restoreDispatchFixtureGenesis(t, other, *genesis, uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight()))
	again, err := other.keeper.readDispatchRecord(other.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.Equal(t, stored, again)
}

// A refused record is refused alone: the other entries of the batch are recorded.
func TestWalkRuleRefusesOneEntryOfTheBatch(t *testing.T) {
	back := [][]walkAsk{{{2, walkTimeout}}}
	for name, tc := range map[string]struct {
		height uint64
		rule   uint32
		rounds [][]walkAsk
		ok     bool
	}{
		"walks back under the new rule":            {1, dispatchWalkFromStart, back, true},
		"walks back before the height":             {1 << 40, dispatchWalkContinues, back, false},
		"walks back while no height is set":        {0, dispatchWalkContinues, back, false},
		"states the new rule and no height is set": {0, dispatchWalkFromStart, nil, false},
		"states nothing and no height is set":      {0, dispatchWalkUnstated, nil, true},
		"states nothing before the height":         {1 << 40, dispatchWalkUnstated, nil, true},
		"states the earlier rule":                  {1 << 40, dispatchWalkContinues, nil, true},
		"states nothing after the height":          {1, dispatchWalkUnstated, nil, false},
		"states a rule nobody knows":               {1, 3, nil, false},
		"states the new rule before the height":    {1 << 40, dispatchWalkFromStart, back, false},
		"old gateway after the height":             {1, dispatchWalkContinues, back, false},
		"old gateway with one round":               {1, dispatchWalkContinues, nil, false},
		"asks on after a voided attempt":           {1, dispatchWalkFromStart, [][]walkAsk{{{2, walkVoided}, {3, walkTimeout}}}, false},
		"asks a rank twice":                        {1, dispatchWalkFromStart, [][]walkAsk{{{2, walkTimeout}}, {{2, walkTimeout}}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDispatchFixture(t)
			f.setWalkHeight(t, tc.height)
			entry := walkedEntry(t, f, 0, tc.rule, tc.rounds...)
			response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}})
			require.NoError(t, err, "never the whole transaction")
			status := response.Results[0].Status
			if tc.ok {
				require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, status, "%v", response.Results[0])
			} else {
				require.NotEqual(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, status)
				require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_TICKET_INVALID, response.Results[0].RejectCode)
				require.Empty(t, f.hub.roleFaults)
			}
		})
	}
}

func TestVoidedAttemptsCountAsSkips(t *testing.T) {
	f := newDispatchFixture(t)
	f.setWalkHeight(t, 1)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	var rounds [][]walkAsk
	for i := range params.Dispatch.MaxSkips + 1 {
		rounds = append(rounds, []walkAsk{{i + 1, walkVoided}})
	}
	for _, over := range []bool{false, true} {
		use := rounds
		if !over {
			use = rounds[:params.Dispatch.MaxSkips]
		}
		entry := walkedEntry(t, f, 0, dispatchWalkFromStart, use...)
		_, ticketHash := entry.Record, [32]byte(entry.Record.DispatchTicketHash)
		err := validateDispatchRecordStructure(entry.Record, entry.WinnerTicket, ticketHash, params.Dispatch.MaxSkips, dispatchWalkFromStart)
		require.Equal(t, over, err != nil, "%v", err)
	}
}

// The rebuttal takes either walk once a height is set, and only then.
func TestUnrecordedWalkBackRebutsAClaim(t *testing.T) {
	for _, height := range []uint64{1, 1 << 40, 0} {
		f := newDispatchFixture(t)
		f.setWalkHeight(t, height)
		entry := walkedEntry(t, f, 0, dispatchWalkFromStart, []walkAsk{{2, walkTimeout}})
		f.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(f.ctx).WithBlockHeight(144))
		server := NewMsgServerImpl(f.keeper)
		created, err := server.ClaimDispatchCompensation(f.ctx, &types.MsgClaimDispatchCompensation{Order: entry.SignedOrder, Ticket: entry.WinnerTicket, Accept: entry.Accept, SubmitterAddress: f.worker})
		require.NoError(t, err)
		attempt := entry.Record.Rounds[1].Attempts[0]
		attempt.Outcome, attempt.TimeoutTierOrZero = walkTimeout, 1
		signDispatchTestMaterial(t, dispatchRecordMessageName, entry.Record, f.hub.keys[entry.Record.BuilderAddress], func(s []byte) { entry.Record.BuilderServiceSignature = s })
		_, err = server.RebutDispatchCompensation(f.ctx, &types.MsgRebutDispatchCompensation{DispatchTicketHash: created.DispatchTicketHash, Record: entry.Record, ResponderAddress: f.hub.builders[0]})
		if height == 0 {
			require.ErrorContains(t, err, "ranks do not increase")
		} else {
			require.NoError(t, err)
		}
	}
}

func TestFullWalkHeightNeedsNotice(t *testing.T) {
	const now = uint64(1_000_000)
	const near = now + fullWalkNoticeBlocks
	for name, tc := range map[string]struct {
		current, next uint64
		ok            bool
	}{
		"stays off":             {0, 0, true},
		"set with notice":       {0, near, true},
		"set too near":          {0, near - 1, false},
		"set in the past":       {0, 1, false},
		"stays after it passed": {1, 1, true},
		"cleared too late":      {near, 0, false},
		"cleared in time":       {near + 1, 0, true},
		"moved too late":        {near, near + 5, false},
		"moved in time":         {near + 1, near + 5, true},
		"moved too near":        {near + 1, near - 1, false},
		"cleared after it":      {now - 1, 0, false},
		"moved after it":        {now - 1, near + 5, false},
	} {
		err := checkFullWalkHeight(tc.current, tc.next, now)
		require.Equal(t, tc.ok, err == nil, "%s: %v", name, err)
	}
	f := newDispatchFixture(t)
	f.setWalkHeight(t, 0)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	server, authority := NewMsgServerImpl(f.keeper), sdk.AccAddress(f.keeper.authority).String()
	params.Dispatch.FullWalkHeight = 200
	_, err = server.UpdateTaskParams(f.ctx, &types.MsgUpdateTaskParams{Authority: authority, Params: params})
	require.ErrorContains(t, err, "full_walk_height")
	params.Dispatch.FullWalkHeight = 200 + fullWalkNoticeBlocks
	_, err = server.UpdateTaskParams(f.ctx, &types.MsgUpdateTaskParams{Authority: authority, Params: params})
	require.NoError(t, err)
	current, err := f.keeper.currentFullWalkHeight(f.ctx)
	require.NoError(t, err)
	require.Equal(t, params.Dispatch.FullWalkHeight, current)
}

// The dispatch cases of this package hold for orders under the full walk too: they
// run again in a second process, whose fixture sets the height.
func TestDispatchCasesUnderTheFullWalk(t *testing.T) {
	if os.Getenv(dispatchFullWalkEnv) != "" {
		t.Skip("already under the full walk")
	}
	if testing.Short() {
		t.Skip("runs the dispatch cases again")
	}
	cmd := exec.Command(os.Args[0], "-test.count=1", "-test.run=Dispatch|Claim|Rebut|Omission|Draw|Roster|Compensation|Attempt|Record|Takeover|Session|Batch|Quota")
	cmd.Env = append(os.Environ(), dispatchFullWalkEnv+"=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.Contains(t, string(out), "PASS")
	require.NotContains(t, string(out), "no tests to run")
}

// A Session opened before the height was set froze parameters without it. Its
// orders follow the current height all the same.
func TestSessionFromBeforeTheHeightFollowsTheCurrentOne(t *testing.T) {
	open := func(t *testing.T) *dispatchFixture {
		f := newDispatchFixture(t)
		f.setWalkHeight(t, 0)
		updateDispatchTestParams(t, f, func(p *types.TaskParamsV1) { p.Dispatch.MaxSkips++ })
		f.setWalkHeight(t, 1)
		frozen, err := f.keeper.ParamsForSession(f.ctx, f.sessionID)
		require.NoError(t, err)
		require.Zero(t, frozen.Dispatch.FullWalkHeight)
		return f
	}
	for _, seed := range []byte{1, 2, 3, 4, 5, 6} {
		f := open(t)
		walk := newChallengedWalk(t, f, seed, false)
		walk.record(t)
		walk.requireNoRoundOverturned(t)
	}
	f := open(t)
	entry := walkedEntry(t, f, 0, dispatchWalkContinues)
	response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}})
	require.NoError(t, err)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_TICKET_INVALID, response.Results[0].RejectCode)
}

// challengedWalk is one order of an honest gateway over a pool of eight members,
// with the rosters a challenger would show.
type challengedWalk struct {
	f       *dispatchFixture
	entry   *types.DispatchEntryV1
	rosters []*types.DispatchRosterV1
	order   []uint32
	back    bool
	// skipped is a member that was free in the last round, stands before the
	// winner and was never asked; -1 if the walk has none to leave out.
	skipped int
}

func walkPool(t *testing.T, f *dispatchFixture) map[uint32]hubtypes.CandidatePoolMemberState {
	t.Helper()
	members := map[uint32]hubtypes.CandidatePoolMemberState{f.hub.member.Slot: f.hub.member}
	if len(f.hub.extraMembers) == 0 {
		for slot := uint32(0); slot < 8; slot++ {
			if slot == f.hub.member.Slot {
				continue
			}
			key := secp.PrivKeyFromBytes(bytes32(0x30 + byte(slot)))
			address := shared.EVMAddressFromSecp256k1PublicKey(key.PubKey())
			operator, err := f.keeper.addressCodec.BytesToString(address[:])
			require.NoError(t, err)
			extra := f.hub.member
			extra.Slot, extra.OperatorAddress, extra.BindingHash = slot, operator, bytes32(0x80+byte(slot))
			f.hub.keys[operator] = key
			f.hub.extraMembers = append(f.hub.extraMembers, extra)
		}
		f.hub.pool.ActiveCount = 8
	}
	for _, member := range f.hub.extraMembers {
		members[member.Slot] = member
	}
	return members
}

// newChallengedWalk walks as the gateway does: in every round the members free at
// that moment, from rank 0, without those asked before. A crossing order was sent
// again after the height: its earlier rounds each went on after the last rank.
func newChallengedWalk(t *testing.T, f *dispatchFixture, seed byte, crossing bool) *challengedWalk {
	t.Helper()
	rng := rand.New(rand.NewPCG(uint64(seed), 7))
	members := walkPool(t, f)
	f.hub.vrf = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, 32))
	stream, err := f.keeper.ReadStream(f.ctx, f.sessionID)
	require.NoError(t, err)
	entry := f.entry(t, f.signedOrder(t, stream.NextExpectedSequence, f.delegateKey), f.hub.builders[0])
	w := &challengedWalk{f: f, entry: entry, skipped: -1}
	record := types.DispatchRecordState{CandidatePoolSnapshotId: f.hub.pool.SnapshotId, VrfEpoch: 1, VrfOutput: entry.Record.VrfOutput, EarliestSubmitHeight: entry.SignedOrder.Order.EarliestSubmitHeight,
		StickySnapshot: &types.DispatchStickySnapshotV1{AnchorSequence: stream.StickyAnchorSequence, AnchorHeight: stream.StickyAnchorHeight, RunCount: stream.StickyRunCount}}
	if stream.XLastRecordWinner != nil {
		record.StickySnapshot.XLastRecordWinner = &types.DispatchStickySnapshotV1_LastRecordWinner{LastRecordWinner: stream.GetLastRecordWinner()}
	}
	pool, classes, err := f.keeper.frozenDispatchPool(f.ctx, record, types.TaskCoreState{ModelId: entry.SignedOrder.Order.ModelId, ProfileVersion: entry.SignedOrder.Order.ProfileVersion})
	require.NoError(t, err)
	require.Len(t, pool, 8)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)

	rounds := 1 + rng.IntN(4)
	asked := map[uint32]bool{}
	last := -1
	var out []*types.DispatchRoundV1
	for number := 0; ; number++ {
		final := number >= rounds-1
		var roster []dispatch.RosterMember
		for _, member := range pool {
			if rng.IntN(3) != 0 || final && len(asked) > 4 {
				roster = append(roster, member)
			}
		}
		if number == 0 {
			if len(roster) == 0 {
				roster = pool
			}
			w.order, entry.Record.StickyApplied, err = dispatchExpectedOrder("dispatch-test", record, roster, pool, classes, params, entry.Record.OrderSequence)
			require.NoError(t, err)
		}
		free := map[uint32]bool{}
		for _, member := range roster {
			free[member.Slot] = true
		}
		from := 0
		if crossing && !final {
			from = last + 1
		}
		var ranks []int
		for rank := from; rank < len(w.order); rank++ {
			if slot := w.order[rank]; free[slot] && !asked[slot] {
				ranks = append(ranks, rank)
			}
		}
		if len(ranks) == 0 {
			require.Less(t, number, 50)
			if final {
				rounds++
			}
			// The gateway keeps no round without an ask.
			number--
			if len(asked) == len(w.order) {
				t.Fatal("every member was asked")
			}
			continue
		}
		stop := rng.IntN(min(len(ranks), 3))
		if !final && len(asked)+stop+1 >= len(w.order) {
			final, rounds = true, number+1
			if crossing {
				ranks = ranks[:0]
				for rank, slot := range w.order {
					if free[slot] && !asked[slot] {
						ranks = append(ranks, rank)
					}
				}
				stop = min(stop, len(ranks)-1)
			}
		}
		digest, err := dispatch.RosterDigest("dispatch-test", [32]byte(entry.Record.TaskId), 120, [32]byte(f.hub.pool.SnapshotId), roster)
		require.NoError(t, err)
		shown := &types.DispatchRosterV1{TaskId: entry.Record.TaskId, ReferenceHeight: 120, CandidatePoolSnapshotId: f.hub.pool.SnapshotId}
		for _, member := range roster {
			shown.Members = append(shown.Members, &types.DispatchRosterMemberV1{Slot: member.Slot, SlotVersion: member.SlotVersion, OperatorAddress: member.OperatorAddress, CandidateWeight: member.CandidateWeight})
		}
		w.rosters = append(w.rosters, shown)
		round := &types.DispatchRoundV1{DispatchRound: uint32(number), HandraiseRootDigest: bytes32(0x62), RosterHash: digest[:]}
		highest := last
		for i, rank := range ranks[:stop+1] {
			slot := w.order[rank]
			attempt := &types.DispatchAttemptV1{DispatchTicketHash: bytes32(byte(0x90 + 16*number + i)), Rank: uint32(rank), Outcome: walkTimeout, TimeoutTierOrZero: 1, RejectDigestOrZero32: make([]byte, 32),
				Member: &types.CandidateMemberRefV1{CandidatePoolSnapshotId: bytes.Clone(f.hub.pool.SnapshotId), Slot: slot, SlotVersion: 1, OperatorAddress: members[slot].OperatorAddress}}
			switch {
			case final && i == stop:
				attempt.Outcome, attempt.TimeoutTierOrZero = walkAccepted, 0
			case i == stop && rng.IntN(2) == 0:
				attempt.Outcome, attempt.TimeoutTierOrZero = walkVoided, 0
			case rng.IntN(3) == 0:
				attempt.Outcome, attempt.TimeoutTierOrZero = types.DispatchAttemptOutcomeV1_DISPATCH_ATTEMPT_OUTCOME_V1_REJECTED, 0
				attempt.RejectDigestOrZero32, attempt.RejectReason = bytes32(0x77), types.DispatchRejectReasonV1_DISPATCH_REJECT_REASON_V1_NO_CAPACITY
			}
			asked[slot] = true
			w.back = w.back || rank < highest
			last = rank
			if final && i < stop {
				w.skipped = i
			}
			round.Attempts = append(round.Attempts, attempt)
		}
		out = append(out, round)
		if final {
			break
		}
	}
	entry.Record.Rounds, entry.Record.WalkRule = out, dispatchWalkFromStart
	w.sign(t)
	return w
}

// sign makes the last attempt the winner and signs everything again.
func (w *challengedWalk) sign(t *testing.T) {
	t.Helper()
	f, entry := w.f, w.entry
	round := entry.Record.Rounds[len(entry.Record.Rounds)-1]
	winner := round.Attempts[len(round.Attempts)-1]
	ticket := entry.WinnerTicket
	ticket.DispatchRound, ticket.Rank, ticket.Target, ticket.RosterHash, ticket.HandraiseRootDigest = round.DispatchRound, winner.Rank, winner.Member, round.RosterHash, round.HandraiseRootDigest
	stream, err := f.keeper.ReadStream(f.ctx, f.sessionID)
	require.NoError(t, err)
	if entry.Record.StickyApplied && winner.Member.OperatorAddress == stream.GetLastRecordWinner() {
		ticket.StickyAnchorSequence, ticket.StickyRunCount = stream.StickyAnchorSequence, stream.StickyRunCount+1
	}
	entry.Record.StickyAnchorSequence, entry.Record.StickyRunCount = ticket.StickyAnchorSequence, ticket.StickyRunCount
	entry.Accept.Member = winner.Member
	builder := f.hub.keys[ticket.BuilderAddress]
	signDispatchTestMaterial(t, dispatchTicketMessageName, ticket, builder, func(s []byte) { ticket.BuilderServiceSignature = s })
	hash, err := dispatchMaterialDigest(dispatchTicketMessageName, ticket)
	require.NoError(t, err)
	entry.Accept.DispatchTicketHash, entry.Record.DispatchTicketHash, winner.DispatchTicketHash = hash[:], hash[:], hash[:]
	signDispatchTestMaterial(t, dispatchAcceptMessageName, entry.Accept, f.hub.keys[winner.Member.OperatorAddress], func(s []byte) { entry.Accept.ServiceSignature = s })
	signDispatchTestMaterial(t, dispatchRecordMessageName, entry.Record, builder, func(s []byte) { entry.Record.BuilderServiceSignature = s })
}

func (w *challengedWalk) record(t *testing.T) {
	t.Helper()
	response, err := NewMsgServerImpl(w.f.keeper).RecordDispatch(w.f.ctx, &types.MsgRecordDispatch{SubmitterAddress: w.f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(w.entry)}})
	require.NoError(t, err)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, response.Results[0].Status, "%v of %v", response.Results[0], w.entry.Record.Rounds)
}

func (w *challengedWalk) challenge(round int) error {
	request := &types.MsgChallengeDispatchDraw{TaskId: w.entry.Record.TaskId, DispatchRound: uint32(round), Roster: w.rosters[round], ChallengerAddress: w.f.owner}
	if round != 0 {
		request.XFirstRoundRoster = &types.MsgChallengeDispatchDraw_FirstRoundRoster{FirstRoundRoster: w.rosters[0]}
	}
	_, err := NewMsgServerImpl(w.f.keeper).ChallengeDispatchDraw(w.f.ctx, request)
	return err
}

func (w *challengedWalk) requireNoRoundOverturned(t *testing.T) {
	t.Helper()
	for round := range w.entry.Record.Rounds {
		require.ErrorContains(t, w.challenge(round), "follows the frozen pool order", "round %d of %v, order %v", round, w.entry.Record.Rounds, w.order)
	}
}

// Every round of an honest record is challenged on chain and none is overturned,
// whether the record walks back, spans the height or follows a sticky order. The
// same record with one ask left out of its last round is overturned.
func TestHonestWalksWithstandEveryDrawChallenge(t *testing.T) {
	count := map[string]int{}
	for seed := range byte(90) {
		crossing, second := seed%3 == 1, seed%3 == 2
		build := func() *challengedWalk {
			f := newDispatchFixture(t)
			f.setWalkHeight(t, 1)
			if second {
				newChallengedWalk(t, f, seed+100, false).record(t)
			}
			return newChallengedWalk(t, f, seed, crossing)
		}
		walk := build()
		walk.record(t)
		walk.requireNoRoundOverturned(t)
		count["orders"]++
		count["rounds"] += len(walk.rosters)
		if walk.back {
			count["walk back"]++
		}
		if crossing && len(walk.rosters) > 1 {
			count["span the height"]++
		}
		if walk.entry.Record.StickyApplied {
			count["sticky"]++
		}
		if walk.skipped < 0 {
			continue
		}
		walk = build()
		last := walk.entry.Record.Rounds[len(walk.rosters)-1]
		last.Attempts = append(last.Attempts[:walk.skipped:walk.skipped], last.Attempts[walk.skipped+1:]...)
		walk.sign(t)
		walk.record(t)
		require.NoError(t, walk.challenge(len(walk.rosters)-1), "left out rank position %d of %v", walk.skipped, last)
		count["one ask left out, overturned"]++
	}
	t.Log(count)
	for _, kind := range []string{"walk back", "span the height", "sticky", "one ask left out, overturned"} {
		require.Greater(t, count[kind], 5, "%s: %v", kind, count)
	}
}

// Rounds that end with a voided attempt and rounds with timed out attempts are
// recorded and follow the draw.
func TestRoundsWithUnansweredAttemptsFollowTheDraw(t *testing.T) {
	for _, voided := range []bool{true, false} {
		f := newDispatchFixture(t)
		f.setWalkHeight(t, 1)
		w := newChallengedWalk(t, f, 9, false)
		pool := w.rosters[0]
		all := walkPool(t, f)
		pool.Members = nil
		var members []dispatch.RosterMember
		weight, err := hubtypes.FrozenWorkerCandidateWeight(f.hub.pool, f.hub.member.WeightInputs, f.hub.member.WeightInputs.Profiles[0])
		require.NoError(t, err)
		for slot := uint32(0); slot < 8; slot++ {
			members = append(members, dispatch.RosterMember{Slot: slot, SlotVersion: 1, OperatorAddress: all[slot].OperatorAddress, CandidateWeight: uint64(weight)})
			pool.Members = append(pool.Members, &types.DispatchRosterMemberV1{Slot: slot, SlotVersion: 1, OperatorAddress: all[slot].OperatorAddress, CandidateWeight: uint64(weight)})
		}
		digest, err := dispatch.RosterDigest("dispatch-test", [32]byte(w.entry.Record.TaskId), 120, [32]byte(f.hub.pool.SnapshotId), members)
		require.NoError(t, err)
		w.rosters, w.entry.Record.Rounds = nil, nil
		for rank, slot := range w.order {
			attempt := &types.DispatchAttemptV1{DispatchTicketHash: bytes32(byte(0xa0 + rank)), Rank: uint32(rank), Outcome: walkTimeout, TimeoutTierOrZero: 1, RejectDigestOrZero32: make([]byte, 32),
				Member: &types.CandidateMemberRefV1{CandidatePoolSnapshotId: bytes.Clone(f.hub.pool.SnapshotId), Slot: slot, SlotVersion: 1, OperatorAddress: all[slot].OperatorAddress}}
			if voided {
				attempt.Outcome, attempt.TimeoutTierOrZero = walkVoided, 0
			}
			if rank == len(w.order)-1 {
				attempt.Outcome, attempt.TimeoutTierOrZero = walkAccepted, 0
			}
			if voided || rank == 0 {
				w.rosters = append(w.rosters, pool)
				w.entry.Record.Rounds = append(w.entry.Record.Rounds, &types.DispatchRoundV1{DispatchRound: uint32(len(w.rosters) - 1), HandraiseRootDigest: bytes32(0x62), RosterHash: digest[:]})
			}
			round := w.entry.Record.Rounds[len(w.rosters)-1]
			round.Attempts = append(round.Attempts, attempt)
		}
		w.sign(t)
		w.record(t)
		w.requireNoRoundOverturned(t)
		require.Empty(t, f.hub.roleFaults)
	}
}

// TestGatewayWalksFollowTheDraw judges walks of the gateway's dispatcher (testdata, or
// the file WALKS names; one JSON object a line) and the same walks with one ask left out.
func TestGatewayWalksFollowTheDraw(t *testing.T) {
	path := os.Getenv("WALKS")
	if path == "" {
		path = "testdata/gateway_walks.jsonl"
	}
	file, err := os.Open(path)
	require.NoError(t, err)
	defer file.Close()
	count := map[string]int{}
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var walk struct {
			Order    []uint32
			Rule     uint32
			MaxSkips uint32
			Rounds   []struct {
				Rule   uint32
				Roster []uint32
				Asks   [][2]uint32
			}
		}
		require.NoError(t, json.Unmarshal(lines.Bytes(), &walk))
		// The rule of the record is that of its last signed order.
		height := uint64(100)
		setWalk := uint64(0)
		if walk.Rule == dispatchWalkFromStart {
			setWalk = 100
		}
		pool := make([]dispatch.RosterMember, len(walk.Order))
		for slot := range pool {
			pool[slot] = dispatch.RosterMember{Slot: uint32(slot), SlotVersion: 1, OperatorAddress: fmt.Sprintf("op%d", slot), CandidateWeight: 1}
		}
		record := types.DispatchRecordState{EarliestSubmitHeight: height, StickySnapshot: &types.DispatchStickySnapshotV1{}, StickyAnchorSequence: 2, StickyRunCount: 1, Winner: &types.CandidateMemberRefV1{}}
		signed := &types.DispatchRecordV1{WalkRule: walk.Rule}
		back, top, crossed, skips, voids := false, -1, false, 0, 0
		var rosters [][]dispatch.RosterMember
		for i, r := range walk.Rounds {
			round := &types.DispatchRoundV1{DispatchRound: uint32(i)}
			first := top
			for _, ask := range r.Asks {
				a := passAttempt(ask[0], walk.Order[ask[0]])
				a.Outcome = types.DispatchAttemptOutcomeV1(ask[1])
				round.Attempts = append(round.Attempts, a)
				back = back || int(ask[0]) < first
				top = max(top, int(ask[0]))
				if a.Outcome != walkAccepted && (a.Outcome != walkVoided || walk.Rule == dispatchWalkFromStart) {
					skips++
				}
				if a.Outcome == walkVoided {
					voids++
				}
			}
			crossed = crossed || r.Rule != walk.Rule
			var roster []dispatch.RosterMember
			for _, slot := range r.Roster {
				roster = append(roster, pool[slot])
			}
			rosters = append(rosters, roster)
			record.Rounds = append(record.Rounds, round)
		}
		signed.Rounds = record.Rounds
		require.LessOrEqual(t, skips, int(walk.MaxSkips), "%s", lines.Text())
		require.NoError(t, validateDispatchRanks(signed, walk.Rule), "%s", lines.Text())
		require.NoError(t, validateDispatchWalk(signed, walk.Rule), "%s", lines.Text())
		for i, roster := range rosters {
			in := dispatchDrawInputs{roster: roster, pool: pool, fullWalkHeight: setWalk}
			require.False(t, dispatchDrawIsWrong(record, 2, uint32(i), in, walk.Order, false), "round %d of %s", i, lines.Text())
		}
		count["walks"]++
		if len(record.Rounds) > 1 {
			count["several rounds"]++
		}
		if back {
			count["walk back"]++
		}
		if crossed {
			count["cross the height"]++
			if back {
				count["cross the height and walk back"]++
			}
		}
		if voids > 0 {
			count["with voided"]++
		}
		// Leave out one ask of a member before the winner: the last round must show it.
		last := record.Rounds[len(record.Rounds)-1]
		if walk.Rule == dispatchWalkFromStart && len(last.Attempts) > 1 {
			keep := last.Attempts
			last.Attempts = keep[1:]
			in := dispatchDrawInputs{roster: rosters[len(rosters)-1], pool: pool, fullWalkHeight: setWalk}
			require.True(t, dispatchDrawIsWrong(record, 2, uint32(len(rosters)-1), in, walk.Order, false), "left out: %s", lines.Text())
			last.Attempts = keep
			count["one left out, found"]++
		}
	}
	require.NoError(t, lines.Err())
	t.Log(count)
	for _, kind := range []string{"several rounds", "walk back", "cross the height", "cross the height and walk back", "with voided", "one left out, found"} {
		require.Greater(t, count[kind], 20, "%s: %v", kind, count)
	}
}

// TestFullWalkHeightIsReadWithoutGas keeps the cost of a rebuttal and a challenge
// what it was before there was a height to read.
func TestFullWalkHeightIsReadWithoutGas(t *testing.T) {
	f := newDispatchFixture(t)
	meter := storetypes.NewGasMeter(1_000_000)
	_, err := f.keeper.currentFullWalkHeight(sdk.UnwrapSDKContext(f.ctx).WithGasMeter(meter))
	require.NoError(t, err)
	require.Zero(t, meter.GasConsumed())
}
