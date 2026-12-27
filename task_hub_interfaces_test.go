package node

import (
	hubkeeper "github.com/TrueOpen/node/x/hub/keeper"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// The Task keeper asks its Hub keeper for this at run time and falls back to the
// live model status, so a Hub that stopped offering it must not build here.
var _ tasktypes.TaskModelStatusKeeper = hubkeeper.Keeper{}
