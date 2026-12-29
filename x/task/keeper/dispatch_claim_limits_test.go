package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

const claimLimitsFixtureHeight = uint64(121)

// newClaimLimitsFixture returns a fixture whose parameters were set by mutate after
// its Session was opened: the Session froze the earlier ones.
func newClaimLimitsFixture(t *testing.T, mutate func(*types.DispatchParamsV1)) *dispatchFixture {
	t.Helper()
	f := newDispatchFixtureAtHeight(t, claimLimitsFixtureHeight)
	f.bumpTaskParams(t, func(p *types.TaskParamsV1) { mutate(&p.Dispatch) })
	return f
}

func excludeUnbondingFrom(height uint64) func(*types.DispatchParamsV1) {
	return func(p *types.DispatchParamsV1) { p.UnbondingClaimExclusionHeight = height }
}

func (f *dispatchFixture) claim(entry *types.DispatchEntryV1) error {
	_, err := NewMsgServerImpl(f.keeper).ClaimDispatchCompensation(f.ctx, &types.MsgClaimDispatchCompensation{Order: entry.SignedOrder, Ticket: entry.WinnerTicket, Accept: entry.Accept, SubmitterAddress: f.worker})
	return err
}

func (f *dispatchFixture) claimAfterDeadline(t *testing.T, entry *types.DispatchEntryV1) error {
	t.Helper()
	_, deadline := f.i4RecordWindow(t, entry)
	dispatchFixtureHeight(f, deadline+1)
	return f.claim(entry)
}

func tierFloor(amount uint64) []hubtypes.WorkerBondFloorV1 {
	return []hubtypes.WorkerBondFloorV1{{ResourceTier: 1, MinBond: shared.NewAmount(amount)}}
}

// A record refused because of the winner's own unbonding excludes its ticket from
// compensation from the configured height on, and is no fault. Before the height,
// and with the height at zero, the claim is registered as it always was.
func TestUnbondingRefusalExcludesCompensationFromItsHeight(t *testing.T) {
	refusals := map[string]func(*dispatchFixture){
		"paused for the unbonding": func(f *dispatchFixture) {
			f.hub.pauseReasons, f.hub.pendingUnbonding = hubtypes.WorkerPauseReasonUnbonding, 1
		},
		"paused for the unbonding and a late submission": func(f *dispatchFixture) {
			f.hub.pauseReasons, f.hub.pendingUnbonding = hubtypes.WorkerPauseReasonUnbonding|1, 1
		},
		"below the tier floor by what it is unbonding": func(f *dispatchFixture) {
			f.hub.quotaTerms.BondFloorByTier = tierFloor(3_000_000)
			f.hub.effectiveBonds = map[string]uint64{f.worker: 2_500_000}
			f.hub.pendingUnbonding = 500_000
		},
		"below the order multiple by what it is unbonding": func(f *dispatchFixture) {
			f.hub.quotaTerms.BondOrderValueMultiple = 1
			f.hub.effectiveBonds = map[string]uint64{f.worker: 0}
			f.hub.pendingUnbonding = 4_000_000
		},
	}
	for name, refuse := range refusals {
		for _, height := range []uint64{0, claimLimitsFixtureHeight + 100, claimLimitsFixtureHeight, 1} {
			f := newClaimLimitsFixture(t, excludeUnbondingFrom(height))
			now, err := currentBlockHeight(f.ctx)
			require.NoError(t, err)
			on := height != 0 && height <= now
			refuse(f)
			entry, result := f.recordResult(t, 0)
			if !on {
				f.requireRefusedWithoutFault(t, entry, result)
				requireClaimed(t, f, entry, f.claimAfterDeadline(t, entry))
				continue
			}
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, result.Status, name)
			require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE, result.RejectCode, name)
			receipt, err := f.keeper.DispatchWinnerIneligible.Get(f.ctx, entry.Accept.DispatchTicketHash)
			require.NoError(t, err, name)
			require.Equal(t, int32(types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNBONDING), receipt.Reason, name)
			require.Empty(t, f.hub.roleFaults, name)
			created, err := f.keeper.TaskCore.Has(f.ctx, entry.Record.TaskId)
			require.NoError(t, err)
			require.False(t, created, name)
			requireNotClaimable(t, f, entry, f.claimAfterDeadline(t, entry))
			require.NoError(t, f.keeper.EnsureDispatchInvariant(f.ctx), name)
		}
	}
}

// A record of a Worker that its open orders leave no room keeps the rules of both cases:
// in time it leaves the receipt and no fault, late it leaves neither from the height on,
// and a bond short by what it is unbonding is an unbonding.
func TestRecordOfAFullWorkerFromTheExclusionHeight(t *testing.T) {
	const (
		full      = types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_LIABILITY_INSUFFICIENT
		unbonding = types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNBONDING
	)
	for name, tc := range map[string]struct {
		height, late, unbonding uint64
		receipt                 types.DispatchWinnerIneligibleReasonV1
	}{
		"in time":                 {height: 1, receipt: full},
		"in time, unbonding":      {height: 1, unbonding: 1_000_000, receipt: unbonding},
		"late":                    {height: 1, late: 1},
		"late, unbonding":         {height: 1, late: 1, unbonding: 1_000_000},
		"in time, height unset":   {receipt: full},
		"unbonding, height unset": {unbonding: 1_000_000, receipt: full},
	} {
		t.Run(name, func(t *testing.T) {
			f := newClaimLimitsFixture(t, excludeUnbondingFrom(tc.height))
			f.hub.waivedBond, f.hub.pendingUnbonding = 4_000_000, tc.unbonding
			f.hub.reservePerDuty, f.hub.inflight = 1_500_000, 2
			entry := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
			_, deadline := f.i4RecordWindow(t, entry)
			dispatchFixtureHeight(f, deadline+tc.late)
			response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}})
			require.NoError(t, err)
			require.Empty(t, f.hub.roleFaults)
			require.Empty(t, f.hub.ineligibleCounts)
			if tc.receipt != 0 {
				f.requireRefusedWithReceipt(t, entry, response.Results[0], tc.receipt)
				requireNotClaimable(t, f, entry, f.claimAfterDeadline(t, entry))
				return
			}
			require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_RECORD_LATE, response.Results[0].RejectCode)
			requireClaimed(t, f, entry, f.claimAfterDeadline(t, entry))
		})
	}
}

// Refusals the winner did not bring about by unbonding are compensated as before.
func TestOtherBondRefusalsStillCarryCompensation(t *testing.T) {
	for name, refuse := range map[string]func(*dispatchFixture){
		"late submission pause": func(f *dispatchFixture) { f.hub.pauseReasons = 1 },
		"jail pause":            func(f *dispatchFixture) { f.hub.pauseReasons = 4 },
		"withdrawn finding":     func(f *dispatchFixture) { f.hub.pauseReasons = hubtypes.WorkerPauseReasonPendingCheat },
		"raised floor":          func(f *dispatchFixture) { f.hub.quotaTerms.BondFloorByTier = tierFloor(9_000_000) },
		"raised floor that the unbonding amount would not reach": func(f *dispatchFixture) {
			f.hub.quotaTerms.BondFloorByTier = tierFloor(9_000_000)
			f.hub.pendingUnbonding = 4_999_999
		},
		"order multiple without an unbonding": func(f *dispatchFixture) {
			f.hub.quotaTerms.BondOrderValueMultiple = 1
			f.hub.effectiveBonds = map[string]uint64{f.worker: 0}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newClaimLimitsFixture(t, excludeUnbondingFrom(1))
			refuse(f)
			entry, result := f.recordResult(t, 0)
			f.requireRefusedWithoutFault(t, entry, result)
			requireClaimed(t, f, entry, f.claimAfterDeadline(t, entry))
		})
	}
}

// A record sent after its deadline was missed by the Task Builder. From the height
// on, what became of the Worker's bond since then leaves no receipt and no fault, and
// the claim is paid, registered before the record or after it. A record in time, and
// every record before the height, is judged as it always was.
func TestLateRecordKeepsTheCompensation(t *testing.T) {
	none := uint64(0)
	for name, bond := range map[string]struct {
		change func(*dispatchFixture)
		faults int
		always bool // the refusal leaves a receipt with the height unset, too
		own    bool // the refusal is for the winner's own unbonding: no fault from the height on
	}{
		"paused for the unbonding": {func(f *dispatchFixture) {
			f.hub.pauseReasons, f.hub.pendingUnbonding = hubtypes.WorkerPauseReasonUnbonding, 1
		}, 0, false, true},
		"unbonding":         {func(f *dispatchFixture) { f.hub.bondStatus = hubtypes.ServiceBondStatusUnbonding }, 1, true, true},
		"insufficient bond": {func(f *dispatchFixture) { f.hub.availableBond = &none }, 1, true, false},
		"insufficient bond by what it is unbonding": {func(f *dispatchFixture) { f.hub.availableBond, f.hub.pendingUnbonding = &none, 4_000_000 }, 1, true, true},
	} {
		for _, tc := range []struct {
			name         string
			height, late uint64
			claimedFirst bool
			receipt      bool
		}{
			{"in time", 1, 0, false, true},
			{"late", 1, 1, false, false},
			{"late after the claim", 1, 1, true, false},
			{"in time, height unset", 0, 0, false, bond.always},
			{"late, height unset", 0, 1, false, bond.always},
			{"late, height not reached", 1_000, 1, false, bond.always},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				f := newClaimLimitsFixture(t, excludeUnbondingFrom(tc.height))
				entry := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
				_, deadline := f.i4RecordWindow(t, entry)
				dispatchFixtureHeight(f, deadline+tc.late)
				if tc.claimedFirst {
					require.NoError(t, f.claim(entry))
				}
				bond.change(f)
				response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}})
				require.NoError(t, err)
				code := types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE
				if tc.height == 1 && tc.late != 0 {
					code = types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_RECORD_LATE
				}
				require.Equal(t, code, response.Results[0].RejectCode)
				excluded, err := f.keeper.DispatchWinnerIneligible.Has(f.ctx, entry.Accept.DispatchTicketHash)
				require.NoError(t, err)
				require.Equal(t, tc.receipt, excluded)
				if tc.receipt {
					faults := bond.faults
					if bond.own && tc.height == 1 {
						faults = 0
					}
					require.Len(t, f.hub.roleFaults, faults)
					requireNotClaimable(t, f, entry, f.claimAfterDeadline(t, entry))
					return
				}
				require.Empty(t, f.hub.roleFaults)
				requireClaimed(t, f, entry, f.claimAfterDeadline(t, entry))
				row, err := f.keeper.readDispatchClaim(f.ctx, entry.Accept.DispatchTicketHash)
				require.NoError(t, err)
				runDispatchFixtureQueue(t, f, dispatchClaimMaturity, row.RebuttalDeadlineHeight+1)
				row, err = f.keeper.readDispatchClaim(f.ctx, entry.Accept.DispatchTicketHash)
				require.NoError(t, err)
				require.Equal(t, types.DispatchCompensationClaimStatusV1_DISPATCH_COMPENSATION_CLAIM_STATUS_V1_PAID, row.Status)
			})
		}
	}
}

// An accept that has expired was recorded too late by the Task Builder, as a record past
// its deadline is: an unbonding since then does not exclude the ticket.
func TestExpiredAcceptKeepsTheCompensation(t *testing.T) {
	const start = uint64(123) // the order's earliest height in the fixture
	for _, expired := range []bool{false, true} {
		f := newDispatchFixtureAtHeight(t, claimLimitsFixtureHeight, func(p *types.TaskParamsV1) {
			p.Dispatch.AcceptExpiryBlocks, p.Dispatch.WorkerRecordWindowBlocks = 5, 10
			p.Dispatch.UnbondingClaimExclusionHeight = 1
		})
		entry := f.entry(t, f.signedOrder(t, 0, f.ownerKey), f.hub.builders[0])
		entry.Accept.AcceptHeight = start
		signDispatchTestMaterial(t, dispatchAcceptMessageName, entry.Accept, f.hub.keys[f.worker], func(signature []byte) { entry.Accept.ServiceSignature = signature })
		height, code := start+5, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WINNER_NOT_ELIGIBLE
		if expired {
			height, code = start+6, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_RECORD_LATE
		}
		dispatchFixtureHeight(f, height)
		f.hub.pauseReasons, f.hub.pendingUnbonding = hubtypes.WorkerPauseReasonUnbonding, 1
		response, err := NewMsgServerImpl(f.keeper).RecordDispatch(f.ctx, &types.MsgRecordDispatch{SubmitterAddress: f.hub.builders[0], Entries: []*types.DispatchRecordEntryV1{dispatchEntryItem(entry)}})
		require.NoError(t, err)
		require.Equal(t, code, response.Results[0].RejectCode)
		excluded, err := f.keeper.DispatchWinnerIneligible.Has(f.ctx, entry.Accept.DispatchTicketHash)
		require.NoError(t, err)
		require.Equal(t, !expired, excluded)
		require.Empty(t, f.hub.roleFaults)
		if err := f.claimAfterDeadline(t, entry); expired {
			requireClaimed(t, f, entry, err)
		} else {
			requireNotClaimable(t, f, entry, err)
		}
	}
}

// Which refusals of a bond that cannot cover the duty are the winner's own unbonding, and
// so no fault. A slash or a tombstone is not, and an unbonding that would not have
// covered the duty either is not.
func TestBondRefusedForUnbonding(t *testing.T) {
	const minStake, inflightCap = uint64(100), uint32(1)
	bond := func(change func(*hubtypes.ServiceBondSnapshot)) hubtypes.ServiceBondSnapshot {
		b := hubtypes.ServiceBondSnapshot{Status: hubtypes.ServiceBondStatusActive, ActiveBond: 50, EffectiveActiveBond: 50, AvailableBond: 50, RequiredTaskLiability: 60}
		change(&b)
		return b
	}
	for name, tc := range map[string]struct {
		bond              hubtypes.ServiceBondSnapshot
		bonded, stakeless bool
	}{
		"slashed":           {bond(func(b *hubtypes.ServiceBondSnapshot) {}), false, false},
		"unbonding all":     {bond(func(b *hubtypes.ServiceBondSnapshot) { b.Status = hubtypes.ServiceBondStatusUnbonding }), true, true},
		"paused":            {bond(func(b *hubtypes.ServiceBondSnapshot) { b.PauseReasons = hubtypes.WorkerPauseReasonUnbonding }), true, false},
		"other pause":       {bond(func(b *hubtypes.ServiceBondSnapshot) { b.PauseReasons = 1 }), false, false},
		"enough with it":    {bond(func(b *hubtypes.ServiceBondSnapshot) { b.PendingUnbonding = 50 }), true, true},
		"too little anyway": {bond(func(b *hubtypes.ServiceBondSnapshot) { b.PendingUnbonding = 9 }), false, false},
		"tombstoned": {bond(func(b *hubtypes.ServiceBondSnapshot) {
			b.Status, b.PendingUnbonding, b.PauseReasons = hubtypes.ServiceBondStatusTombstoned, 50, hubtypes.WorkerPauseReasonUnbonding
		}), false, false},
	} {
		t.Run(name, func(t *testing.T) {
			for stakeless, want := range map[bool]bool{false: tc.bonded, true: tc.stakeless} {
				require.NotEqual(t, types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNSPECIFIED, dispatchWinnerBondRefusal(tc.bond, minStake, stakeless, inflightCap))
				require.Equal(t, want, bondRefusedForUnbonding(tc.bond, minStake, stakeless, inflightCap), "stakeless %v", stakeless)
			}
		})
	}
}

// A Worker without a bond has nothing to unbond: the rule never applies to it.
func TestNoBondIsNeverRefusedForUnbonding(t *testing.T) {
	refuse := func(bond hubtypes.ServiceBondSnapshot) error {
		return dispatchWinnerOrderMultipleRefusal(bond, 100, 1)
	}
	require.False(t, refusedForOwnUnbonding(hubtypes.ServiceBondSnapshot{}, refuse))
	require.True(t, refusedForOwnUnbonding(hubtypes.ServiceBondSnapshot{PendingUnbonding: 100}, refuse))
	require.True(t, refusedForOwnUnbonding(hubtypes.ServiceBondSnapshot{EffectiveActiveBond: 1, PendingUnbonding: ^uint64(0)}, refuse))
}

// One Worker registers at most the configured number of claims in the window, over
// all its tickets. A claim above it is not consumed and is registered once the
// window has moved on. Another Worker has its own count.
func TestWorkerClaimLimitOverAWindow(t *testing.T) {
	const window, limit = uint64(10), uint32(2)
	f := newClaimLimitsFixture(t, limitClaims(window, limit))
	var entries []*types.DispatchEntryV1
	for sequence := uint64(0); sequence < 4; sequence++ {
		entries = append(entries, f.entry(t, f.signedOrder(t, sequence, f.ownerKey), f.hub.builders[0]))
	}
	_, deadline := f.i4RecordWindow(t, entries[0])
	first := deadline + 1
	refused := func(entry *types.DispatchEntryV1) {
		t.Helper()
		err := f.claim(entry)
		code, ok := dispatchRejectionCode(err)
		require.True(t, ok, "%v", err)
		require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_COMPENSATION_CLAIM_LIMIT, code)
		_, err = f.keeper.readDispatchClaim(f.ctx, entry.Accept.DispatchTicketHash)
		require.ErrorIs(t, err, collections.ErrNotFound)
	}
	dispatchFixtureHeight(f, first)
	require.NoError(t, f.claim(entries[0]))
	dispatchFixtureHeight(f, first+3)
	require.NoError(t, f.claim(entries[1]))
	refused(entries[2]) // in the block of the second
	require.NoError(t, f.claim(entries[0]), "sending a registered claim again is no new claim")
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.NoError(t, f.keeper.checkDispatchClaimLimit(f.ctx, f.owner, first+3, params.Dispatch), "another account has its own count")

	dispatchFixtureHeight(f, first+window-1)
	refused(entries[2]) // the last block that still counts the first
	dispatchFixtureHeight(f, first+window)
	require.NoError(t, f.claim(entries[2]))
	refused(entries[3])
	dispatchFixtureHeight(f, first+window+3)
	require.NoError(t, f.claim(entries[3]))
	require.NoError(t, f.keeper.EnsureDispatchInvariant(f.ctx))
}

func limitClaims(window uint64, limit uint32) func(*types.DispatchParamsV1) {
	return func(p *types.DispatchParamsV1) { p.WorkerClaimWindowBlocks, p.MaxWorkerClaimsPerWindow = window, limit }
}

func (f *dispatchFixture) claimWorkerRows(t *testing.T) (count int) {
	t.Helper()
	require.NoError(t, f.keeper.DispatchClaimByWorker.Walk(f.ctx, nil, func(types.DispatchClaimByWorkerKeyTriple) (bool, error) {
		count++
		return false, nil
	}))
	return count
}

// A claim above the limit is not due, so it is not admitted without a fee, and is due
// again when the handler registers it.
func TestClaimOverTheLimitIsNotDue(t *testing.T) {
	const window = uint64(10)
	f := newClaimLimitsFixture(t, limitClaims(window, 1))
	first := f.entry(t, f.signedOrder(t, 0, f.ownerKey), f.hub.builders[0])
	second := f.entry(t, f.signedOrder(t, 1, f.ownerKey), f.hub.builders[0])
	due := func(entry *types.DispatchEntryV1) bool {
		return f.keeper.DispatchClaimDue(f.ctx, &types.MsgClaimDispatchCompensation{Order: entry.SignedOrder, Ticket: entry.WinnerTicket, Accept: entry.Accept, SubmitterAddress: f.worker})
	}
	_, deadline := f.i4RecordWindow(t, first)
	dispatchFixtureHeight(f, deadline+1)
	require.True(t, due(first))
	require.True(t, due(second))
	require.NoError(t, f.claim(first))
	require.False(t, due(second))
	require.Error(t, f.claim(second))
	dispatchFixtureHeight(f, deadline+window)
	require.False(t, due(second))
	dispatchFixtureHeight(f, deadline+1+window)
	require.True(t, due(second))
	require.NoError(t, f.claim(second))
}

// A claim that was dismissed still counts until its window has moved on: the limit is
// on what one Worker registers, whatever became of it.
func TestDismissedClaimCountsAgainstTheLimit(t *testing.T) {
	const window = uint64(50)
	f := newClaimLimitsFixture(t, limitClaims(window, 1))
	first := f.entry(t, f.signedOrder(t, 0, f.ownerKey), f.hub.builders[0])
	second := f.entry(t, f.signedOrder(t, 1, f.ownerKey), f.hub.builders[0])
	_, deadline := f.i4RecordWindow(t, first)
	dispatchFixtureHeight(f, deadline+1)
	require.NoError(t, f.claim(first))
	row, err := f.keeper.readDispatchClaim(f.ctx, first.Accept.DispatchTicketHash)
	require.NoError(t, err)
	row.Status = types.DispatchCompensationClaimStatusV1_DISPATCH_COMPENSATION_CLAIM_STATUS_V1_DISMISSED
	row.XResolvedHeight = &types.DispatchCompensationClaimState_ResolvedHeight{ResolvedHeight: deadline + 2}
	require.NoError(t, f.keeper.writeDispatchClaim(f.ctx, row))
	require.Equal(t, 1, f.claimWorkerRows(t))
	dispatchFixtureHeight(f, deadline+window)
	require.Error(t, f.claim(second))
	dispatchFixtureHeight(f, deadline+1+window)
	require.NoError(t, f.claim(second))
	require.NoError(t, f.keeper.EnsureDispatchInvariant(f.ctx))
}

// With the limit off a claim leaves no row of the index, and with it on the row costs a
// transaction no gas. Rows that are left when the limit is turned off go with their
// claims.
func TestClaimWorkerIndexIsFreeAndOnlyKeptWithTheLimit(t *testing.T) {
	cost := func(mutate func(*types.DispatchParamsV1)) (*dispatchFixture, *types.DispatchEntryV1, uint64) {
		f := newClaimLimitsFixture(t, mutate)
		entry := f.entry(t, f.signedOrder(t, 0, f.ownerKey), f.hub.builders[0])
		require.NoError(t, f.claimAfterDeadline(t, entry))
		row, err := f.keeper.readDispatchClaim(f.ctx, entry.Accept.DispatchTicketHash)
		require.NoError(t, err)
		ctx := sdk.UnwrapSDKContext(f.ctx).WithGasMeter(storetypes.NewInfiniteGasMeter())
		require.NoError(t, f.keeper.writeDispatchClaim(sdk.WrapSDKContext(ctx), row))
		return f, entry, ctx.GasMeter().GasConsumed()
	}
	off, _, offGas := cost(func(*types.DispatchParamsV1) {})
	on, entry, onGas := cost(limitClaims(10, 5))
	require.Zero(t, off.claimWorkerRows(t))
	require.Equal(t, 1, on.claimWorkerRows(t))
	require.NotZero(t, offGas)
	require.Equal(t, offGas, onGas)
	claim, err := on.keeper.readDispatchClaim(on.ctx, entry.Accept.DispatchTicketHash)
	require.NoError(t, err)
	state, err := on.keeper.dispatchClaimToStore(claim)
	require.NoError(t, err)
	cached, _ := sdk.UnwrapSDKContext(on.ctx).CacheContext()
	cached = cached.WithGasMeter(storetypes.NewInfiniteGasMeter())
	require.NoError(t, on.keeper.unindexDispatchClaimByWorker(cached, state))
	require.Zero(t, cached.GasMeter().GasConsumed())

	on.bumpTaskParams(t, func(p *types.TaskParamsV1) { limitClaims(0, 0)(&p.Dispatch) })
	row, err := on.keeper.readDispatchClaim(on.ctx, entry.Accept.DispatchTicketHash)
	require.NoError(t, err)
	runDispatchFixtureQueue(t, on, dispatchClaimMaturity, row.RebuttalDeadlineHeight+1)
	require.Zero(t, on.claimWorkerRows(t))
	require.NoError(t, on.keeper.EnsureDispatchInvariant(on.ctx))
}

// Without the limit nothing is counted.
func TestWorkerClaimsAreUnlimitedAtDefaults(t *testing.T) {
	f := newDispatchFixtureAtHeight(t, claimLimitsFixtureHeight)
	var entries []*types.DispatchEntryV1
	for sequence := uint64(0); sequence < 4; sequence++ {
		entries = append(entries, f.entry(t, f.signedOrder(t, sequence, f.ownerKey), f.hub.builders[0]))
	}
	_, deadline := f.i4RecordWindow(t, entries[0])
	dispatchFixtureHeight(f, deadline+1)
	for _, entry := range entries {
		require.NoError(t, f.claim(entry))
	}
}

// The Worker index follows its claim: one row while the claim is kept, none after.
func TestClaimWorkerIndexIsRemovedWithItsClaim(t *testing.T) {
	f := newDispatchFixture(t)
	f.bumpTaskParams(t, func(p *types.TaskParamsV1) { limitClaims(10, 5)(&p.Dispatch) })
	entry := f.entry(t, f.signedOrder(t, 0, f.ownerKey), f.hub.builders[0])
	claim := dispatchFixtureClaim(t, f, entry, 144)
	require.Equal(t, 1, f.claimWorkerRows(t))
	runDispatchFixtureQueue(t, f, dispatchClaimMaturity, claim.RebuttalDeadlineHeight+1)
	require.Equal(t, 1, f.claimWorkerRows(t))
	prune, _, found, err := nextSweepRow(f.ctx, f.keeper, f.keeper.DispatchClaimPrune, nil, pairHeight[[]byte], ^uint64(0))
	require.NoError(t, err)
	require.True(t, found)
	runDispatchFixtureQueue(t, f, dispatchClaimPruning, prune.K1())
	require.Zero(t, f.claimWorkerRows(t))
}

// A genesis import fills the Worker index from the claims, so the count goes on
// where it was. A row without its claim fails the invariant.
func TestClaimWorkerIndexIsRebuiltAtGenesisImport(t *testing.T) {
	f := newDispatchFixture(t)
	f.bumpTaskParams(t, func(p *types.TaskParamsV1) { limitClaims(10, 5)(&p.Dispatch) })
	entry := f.entry(t, f.signedOrder(t, 0, f.ownerKey), f.hub.builders[0])
	claim := dispatchFixtureClaim(t, f, entry, 144)
	genesis, err := f.keeper.ExportGenesis(f.ctx)
	require.NoError(t, err)
	fresh := initInternalFixtureWithHub(t, f.hub)
	require.NoError(t, fresh.keeper.Params.Remove(fresh.ctx))
	fresh.ctx = sdk.WrapSDKContext(sdk.UnwrapSDKContext(fresh.ctx).WithChainID("dispatch-test").WithBlockHeight(sdk.UnwrapSDKContext(f.ctx).BlockHeight() + 1))
	require.NoError(t, fresh.keeper.InitGenesis(fresh.ctx, *genesis))
	params := types.DispatchParamsV1{WorkerClaimWindowBlocks: 10, MaxWorkerClaimsPerWindow: 1}
	require.Error(t, fresh.keeper.checkDispatchClaimLimit(fresh.ctx, f.worker, claim.ClaimedHeight, params))
	require.NoError(t, fresh.keeper.EnsureDispatchInvariant(fresh.ctx))

	state, err := fresh.keeper.dispatchClaimToStore(claim)
	require.NoError(t, err)
	stray := dispatchClaimWorkerKey(state)
	require.NoError(t, fresh.keeper.DispatchClaimByWorker.Set(fresh.ctx, collections.Join3(stray.K1(), stray.K2()+1, stray.K3())))
	require.ErrorContains(t, fresh.keeper.EnsureDispatchInvariant(fresh.ctx), "claim Worker index")
}
