package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"
)

func TestPendingPenaltyShowsTheOrdersOfAConviction(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.hit(t, 1, nil, [][]byte{f.orders[1]}, false)
	f.hit(t, 2, nil, [][]byte{f.orders[2]}, false)
	_, err := f.convict(convict)
	require.NoError(t, err)
	f.hit(t, 3, nil, [][]byte{f.orders[0]}, false)
	effect := f.pendingEffects(t)[0]
	require.Equal(t, []uint64{1, 2}, effect.IncidentIds)

	q := NewQueryServerImpl(f.keeper)
	out, err := q.PendingPenalty(f.ctx, &types.QueryPendingPenaltyRequest{Kind: penaltyOfWorker, PenaltyId: effect.EffectId})
	require.NoError(t, err)
	require.Equal(t, types.PendingPenaltyV1{
		Kind: penaltyOfWorker, PenaltyId: effect.EffectId, OperatorAddress: f.worker, Worker: &effect, Hits: f.hits(t)[:2],
	}, out.Penalty)
	require.Equal(t, [][]byte{f.orders[1]}, out.Penalty.Hits[0].ProbeTaskIds)

	list, err := q.PendingPenalties(f.ctx, &types.QueryPendingPenaltiesRequest{})
	require.NoError(t, err)
	out.Penalty.Hits = nil
	require.Equal(t, []types.PendingPenaltyV1{out.Penalty}, list.Penalties, "the list leaves the hits out")
}

func TestPendingPenaltyShowsHowLongAHoldLasts(t *testing.T) {
	f, verifier, review := newVerifierPenaltyFixture(t)
	penalty := f.verifierPenalty(t, verifier, 2_000, 1_000)
	effect := types.PendingCheatEffectState{EffectId: 7, Worker: f.worker, ManualHold: true, WaitingSinceHeight: 1_000}
	require.NoError(t, f.keeper.V1C2.PendingEffect.Set(f.ctx, effect.EffectId, effect))

	q := NewQueryServerImpl(f.keeper)
	get := func(kind types.PendingPenaltyKindV1, id uint64) (types.PendingPenaltyV1, error) {
		out, err := q.PendingPenalty(f.ctx, &types.QueryPendingPenaltyRequest{Kind: kind, PenaltyId: id})
		if err != nil {
			return types.PendingPenaltyV1{}, err
		}
		return out.Penalty, nil
	}
	shown, err := get(penaltyOfVerifier, penalty.PenaltyId)
	require.NoError(t, err)
	require.Equal(t, types.PendingPenaltyV1{Kind: penaltyOfVerifier, PenaltyId: penalty.PenaltyId, OperatorAddress: verifier, Verifier: &penalty}, shown)

	require.NoError(t, f.resolveVerifier(1_001, review, actHold, penalty.PenaltyId))
	shown, err = get(penaltyOfVerifier, penalty.PenaltyId)
	require.NoError(t, err)
	require.Equal(t, uint64(1_001+testHold), shown.WaitEndHeight)
	require.Equal(t, review, shown.Verifier.HeldByAddress)
	shown, err = get(penaltyOfWorker, effect.EffectId)
	require.NoError(t, err)
	require.Equal(t, uint64(1_000+testHold), shown.WaitEndHeight)

	require.NoError(t, f.resolveVerifier(1_002, review, actCancel, penalty.PenaltyId))
	for _, refused := range []struct {
		kind types.PendingPenaltyKindV1
		id   uint64
		code codes.Code
	}{
		{penaltyOfVerifier, penalty.PenaltyId, codes.NotFound},
		{penaltyOfVerifier, effect.EffectId, codes.NotFound},
		{penaltyOfWorker, 8, codes.NotFound},
		{penaltyOfWorker, 0, codes.InvalidArgument},
		{penaltyOfAnyone, effect.EffectId, codes.InvalidArgument},
		{3, effect.EffectId, codes.InvalidArgument},
	} {
		_, err := get(refused.kind, refused.id)
		require.Equal(t, refused.code, status.Code(err), refused)
	}
}

func TestPendingPenaltiesArePagedAcrossBothKinds(t *testing.T) {
	f, verifier, _ := newVerifierPenaltyFixture(t)
	other := c3Addr(0xb2)
	f.addVerifier(t, other)
	type row struct {
		kind types.PendingPenaltyKindV1
		id   uint64
	}
	var workers, verifiers []row
	for id := uint64(1); id <= 3; id++ {
		effect := types.PendingCheatEffectState{EffectId: id, Worker: f.worker, ConfirmedHeight: 1_000, ExecuteAtHeight: 2_000}
		require.NoError(t, f.keeper.V1C2.PendingEffect.Set(f.ctx, id, effect))
		key, err := f.keeper.v1WorkerKey(f.worker)
		require.NoError(t, err)
		require.NoError(t, f.keeper.V1C2.WorkerPendingIdx.Set(f.ctx, collections.Join(key, id)))
		workers = append(workers, row{penaltyOfWorker, id})
	}
	for i, address := range []string{verifier, other, verifier} {
		_, err := f.keeper.v1QueuePenalty(f.at(1_000), address, bytes32(byte(0x90+i)), wrongVote, 2_000, false, f.v1Params, 1_000)
		require.NoError(t, err)
		verifiers = append(verifiers, row{penaltyOfVerifier, uint64(i + 1)})
	}
	all := append(append([]row{}, workers...), verifiers...)

	q := NewQueryServerImpl(f.keeper)
	pages := func(req types.QueryPendingPenaltiesRequest) (got []row, count int) {
		for {
			out, err := q.PendingPenalties(f.ctx, &req)
			require.NoError(t, err)
			count++
			for _, p := range out.Penalties {
				got = append(got, row{p.Kind, p.PenaltyId})
				require.Equal(t, p.Kind == penaltyOfWorker, p.Worker != nil)
				require.Equal(t, p.Kind == penaltyOfVerifier, p.Verifier != nil)
			}
			if out.NextKind == 0 {
				require.Zero(t, out.NextId)
				return got, count
			}
			req.StartAfterKind, req.StartAfterId = out.NextKind, out.NextId
		}
	}
	for limit, want := range map[uint32]int{0: 1, 1: 6, 2: 3, 3: 2, 4: 2, 5: 2, 6: 1, 7: 1} {
		got, count := pages(types.QueryPendingPenaltiesRequest{Limit: limit})
		require.Equal(t, all, got, limit)
		require.Equal(t, want, count, limit)
	}
	for _, c := range []struct {
		req  types.QueryPendingPenaltiesRequest
		want []row
	}{
		{types.QueryPendingPenaltiesRequest{Kind: penaltyOfWorker}, workers},
		{types.QueryPendingPenaltiesRequest{Kind: penaltyOfVerifier}, verifiers},
		{types.QueryPendingPenaltiesRequest{OperatorAddress: f.worker}, workers},
		{types.QueryPendingPenaltiesRequest{OperatorAddress: verifier}, []row{verifiers[0], verifiers[2]}},
		{types.QueryPendingPenaltiesRequest{OperatorAddress: other}, verifiers[1:2]},
		{types.QueryPendingPenaltiesRequest{OperatorAddress: other, Kind: penaltyOfWorker}, nil},
		{types.QueryPendingPenaltiesRequest{OperatorAddress: f.authority}, nil},
	} {
		for limit := uint32(1); limit <= 7; limit++ {
			c.req.Limit = limit
			got, _ := pages(c.req)
			require.Equal(t, c.want, got, c.req)
		}
	}
	for _, req := range []*types.QueryPendingPenaltiesRequest{
		nil,
		{Kind: 3},
		{Kind: -1},
		{StartAfterKind: 3, StartAfterId: 1},
		{StartAfterKind: 1},
		{StartAfterId: 1},
		{OperatorAddress: "nobody"},
	} {
		_, err := q.PendingPenalties(f.ctx, req)
		require.Equal(t, codes.InvalidArgument, status.Code(err), req)
	}
}
