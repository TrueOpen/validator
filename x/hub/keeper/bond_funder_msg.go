package keeper

import (
	"context"

	"github.com/TrueOpen/node/x/hub/types"
)

// RegisterBondFunder needs Hub parameter schema version 4, which this binary does
// not accept.
func (m *msgServer) RegisterBondFunder(context.Context, *types.MsgRegisterBondFunder) (*types.MsgRegisterBondFunderResponse, error) {
	return nil, errNeedsHubSchemaV4
}
