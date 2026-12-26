package app

import (
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubkeeper "github.com/TrueOpen/node/x/hub/keeper"
)

// The economic modules read these facts through a type assertion on the keeper
// they are given. The concrete keeper must keep providing them, or the
// assertion fails at run time.
var _ emissiontypes.HubPoolKeeper = hubkeeper.Keeper{}
