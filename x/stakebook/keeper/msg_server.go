package keeper

import "github.com/TrueOpen/node/x/stakebook/types"

// msgServer answers every message it has no method for with Unimplemented.
type msgServer struct {
	types.UnimplementedMsgServer
	k Keeper
}

func NewMsgServerImpl(k Keeper) types.MsgServer { return &msgServer{k: k} }
