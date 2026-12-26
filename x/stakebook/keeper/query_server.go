package keeper

import (
	"context"

	"github.com/TrueOpen/node/x/stakebook/types"
)

// queryServer answers every query it has no method for with Unimplemented.
type queryServer struct {
	types.UnimplementedQueryServer
	k Keeper
}

func NewQueryServerImpl(k Keeper) types.QueryServer { return &queryServer{k: k} }

func (q *queryServer) Params(ctx context.Context, _ *types.QueryParamsRequest) (*types.QueryParamsResponse, error) {
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	meta, err := q.k.ParamsMeta.Get(ctx)
	if err != nil {
		return nil, err
	}
	return &types.QueryParamsResponse{Params: params, Meta: meta}, nil
}
