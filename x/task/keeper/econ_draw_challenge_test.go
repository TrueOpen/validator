package keeper

import (
	"bytes"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

func (f *dispatchFixture) challengeDraw(entry *types.DispatchEntryV1, roster *types.DispatchRosterV1) error {
	_, err := NewMsgServerImpl(f.keeper).ChallengeDispatchDraw(f.ctx, &types.MsgChallengeDispatchDraw{TaskId: entry.Record.TaskId, Roster: roster, ChallengerAddress: f.owner})
	return err
}

// A gateway that ordered the Workers in another way than the draw is paid without
// emission and cannot be punished for it. The same record is a fault if it is DRAWN,
// and under an older fee rule.
func TestCommercialOrderClaimsNoDraw(t *testing.T) {
	for _, kind := range []types.DispatchBasisKindV1{basisDrawn, basisRenewal, basisCommercial, types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_UNSPECIFIED} {
		t.Run(kind.String(), func(t *testing.T) {
			f, _ := newFeeRule5DispatchFixture(t)
			entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
			roster := f.committedRoster(t, entry, 1) // a wrong weight: the draw is wrong
			_, err := f.recordEntry(entry)
			require.NoError(t, err)
			key := types.NewTaskKey(entry.Record.TaskId)
			basis, err := f.keeper.Econ.DispatchBasis.Get(f.ctx, key)
			require.NoError(t, err)
			basis.Kind = kind
			if kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_UNSPECIFIED {
				require.NoError(t, f.keeper.Econ.DispatchBasis.Remove(f.ctx, key))
			} else {
				require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, key, basis))
			}
			err = f.challengeDraw(entry, roster)
			if kind == basisCommercial {
				require.ErrorContains(t, err, "claims no draw")
				return
			}
			require.NoError(t, err)
		})
	}
}

// A gateway that did not promote the last winner, because it was busy, drew without
// favor: DRAWN, and no fault. A promotion the chain does not allow stays one.
func TestUnclaimedStickyIsNoFault(t *testing.T) {
	record := types.DispatchRecordState{StickySnapshot: &types.DispatchStickySnapshotV1{XLastRecordWinner: &types.DispatchStickySnapshotV1_LastRecordWinner{LastRecordWinner: "w"}}}
	require.Empty(t, withoutUnclaimedSticky(record).StickySnapshot.GetLastRecordWinner())
	require.Equal(t, "w", record.StickySnapshot.GetLastRecordWinner(), "the stored record is not changed")
	record.StickyApplied = true
	require.Equal(t, "w", withoutUnclaimedSticky(record).StickySnapshot.GetLastRecordWinner())
}

// An order found dispatched twice before it was recorded earns no emission when a
// clean record of it follows. Another gateway's record of the same order is not
// touched, and the row goes when no record can come any more.
func TestDoubleDispatchBeforeTheRecordBarsEmission(t *testing.T) {
	f, stub := newFeeRule5DispatchFixture(t)
	entry := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
	double := *entry.Record
	round := *entry.Record.Rounds[0]
	second := *round.Attempts[0]
	second.Rank, second.DispatchTicketHash = 1, bytes32(0x94)
	round.Attempts = append(append([]*types.DispatchAttemptV1(nil), round.Attempts...), &second)
	double.Rounds = []*types.DispatchRoundV1{&round}
	double.BuilderServiceSignature = nil
	signDispatchTestMaterial(t, dispatchRecordMessageName, &double, f.hub.keys[double.BuilderAddress], func(s []byte) { double.BuilderServiceSignature = s })
	response, err := NewMsgServerImpl(f.keeper).ChallengeDispatchDoubleDispatch(f.ctx, &types.MsgChallengeDispatchDoubleDispatch{Order: entry.SignedOrder, Record: &double, ChallengerAddress: f.owner})
	require.NoError(t, err)
	require.Equal(t, types.DispatchChallengeStatusV1_DISPATCH_CHALLENGE_STATUS_V1_UPHELD, response.Challenge.Status)
	for builder, want := range map[string]bool{f.hub.builders[0]: true, f.hub.builders[1]: false} {
		barred, err := f.keeper.barredFromEmission(f.ctx, entry.Record.TaskId, builder)
		require.NoError(t, err)
		require.Equal(t, want, barred)
	}
	result, err := f.recordEntry(entry)
	require.NoError(t, err)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, "the order is served and paid")
	require.Equal(t, basisCommercial, basisKind(t, f.keeper, f.ctx, entry.Record.TaskId))

	due := pendingRevocations(t, f.keeper, f.ctx)
	require.Len(t, due, 1)
	require.NoError(t, f.keeper.processRevocations(f.ctx, due[0]-1))
	require.Len(t, pendingRevocations(t, f.keeper, f.ctx), 1)
	require.NoError(t, f.keeper.processRevocations(f.ctx, due[0]))
	require.Empty(t, pendingRevocations(t, f.keeper, f.ctx))
	barred, err := f.keeper.barredFromEmission(f.ctx, entry.Record.TaskId, f.hub.builders[0])
	require.NoError(t, err)
	require.False(t, barred)
	require.NotContains(t, stub.calls, "RevokeOrderFlow")
}

// The row of a barred gateway leaves the renewals of an order another gateway
// recorded alone.
func TestBarredGatewayDoesNotHurtTheOneThatRecorded(t *testing.T) {
	f, _ := newFeeRule5DispatchFixture(t)
	first := f.entry(t, f.feeRule5Order(t, 0, 0), f.hub.builders[0])
	height := uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight())
	f.keeper.barFromEmission(f.ctx, first.Record.TaskId, f.hub.builders[1], height)
	_, err := f.recordEntry(first)
	require.NoError(t, err)
	require.Equal(t, basisDrawn, basisKind(t, f.keeper, f.ctx, first.Record.TaskId))
	second := f.entry(t, f.feeRule5Order(t, 1, 0), f.hub.builders[0])
	_, err = f.recordEntry(second)
	require.NoError(t, err)
	require.NoError(t, f.keeper.Econ.DispatchBasis.Set(f.ctx, second.Record.TaskId, types.TaskDispatchBasisState{
		TaskId: bytes.Clone(second.Record.TaskId), Kind: basisRenewal, AnchorTaskIdOrZero32: first.Record.TaskId,
	}))
	require.NoError(t, f.keeper.processRevocations(f.ctx, height+1))
	require.Equal(t, basisDrawn, basisKind(t, f.keeper, f.ctx, first.Record.TaskId))
	require.Equal(t, basisRenewal, basisKind(t, f.keeper, f.ctx, second.Record.TaskId))
}

// Fee rule 5 does not come into force with a challenge window that closes before
// anybody can use it.
func TestFeeRule5NeedsLongChallengeWindows(t *testing.T) {
	f, _ := newFeeRule5DispatchFixture(t)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	params.Dispatch.DispatchChallengeWindowBlocks = types.MinFeeRule5DispatchChallengeWindowBlocks
	params.Dispatch.DispatchChallengeResponseBlocks = types.MinFeeRule5DispatchChallengeResponseBlocks
	require.NoError(t, f.keeper.checkFeeRule5Params(f.ctx, params))
	for _, shorten := range []func(*types.DispatchParamsV1){
		func(p *types.DispatchParamsV1) { p.DispatchChallengeWindowBlocks-- },
		func(p *types.DispatchParamsV1) { p.DispatchChallengeResponseBlocks-- },
	} {
		short := params
		shorten(&short.Dispatch)
		require.ErrorIs(t, f.keeper.checkFeeRule5Params(f.ctx, short), types.ErrFeeRule5Unavailable)
		require.Error(t, f.keeper.initFeeRule5Genesis(f.ctx, types.GenesisState{Params: short}))
		short.Fee.FeeRuleVersion = types.TaskFeeRuleVersionV3
		require.NoError(t, f.keeper.checkFeeRule5Params(f.ctx, short), "an older fee rule keeps its windows")
	}
}
