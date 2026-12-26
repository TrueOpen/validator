package keeper

import "github.com/TrueOpen/node/x/custody/types"

// queryServer answers every query it has no method for with Unimplemented.
type queryServer struct {
	types.UnimplementedQueryServer
	k Keeper
}

func NewQueryServerImpl(k Keeper) types.QueryServer { return &queryServer{k: k} }
