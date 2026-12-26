package app

import (
	"context"
	"errors"

	"cosmossdk.io/depinject"
	sdk "github.com/cosmos/cosmos-sdk/types"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubkeeper "github.com/TrueOpen/node/x/hub/keeper"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	taskkeeper "github.com/TrueOpen/node/x/task/keeper"
)

// StakebookHub is the x/hub of x/stakebook. Some of what the stakebook asks
// about a node or a gateway only x/task knows, and x/task is built after both,
// so the application connects it later. Every copy shares the connection.
type StakebookHub struct {
	hub  hubkeeper.Keeper
	task *taskkeeper.Keeper
}

var (
	_ stakebooktypes.HubKeeper        = StakebookHub{}
	_ stakebooktypes.ServiceBondHub   = StakebookHub{}
	_ stakebooktypes.ServiceBondCover = StakebookHub{}
	_ stakebooktypes.GatewayOrderView = StakebookHub{}
)

func ProvideStakebookHub(hub hubkeeper.Keeper) StakebookHub {
	return StakebookHub{hub: hub, task: new(taskkeeper.Keeper)}
}

// StakebookHubBindings names the hub of every module that asks for one by an
// interface StakebookHub satisfies too.
var StakebookHubBindings = []depinject.Config{
	bindGuardedInterface[stakebooktypes.HubKeeper, StakebookHub](),
	bindGuardedInterface[emissiontypes.HubKeeper, hubkeeper.Keeper](),
	bindGuardedInterface[custodytypes.HubKeeper, hubkeeper.Keeper](),
}

func (h StakebookHub) connect(task taskkeeper.Keeper) { *h.task = task }

// withTask is the hub keeper that also sees the open work of a node.
func (h StakebookHub) withTask() hubkeeper.Keeper { return h.hub.WithWorkerSettlementView(*h.task) }

func (h StakebookHub) GetHubParams(ctx sdk.Context) hubtypes.HubParamsSnapshot {
	return h.hub.GetHubParams(ctx)
}

func (h StakebookHub) CreditSecurityFund(ctx context.Context, amount uint64) error {
	return h.hub.CreditSecurityFund(ctx, amount)
}

func (h StakebookHub) CreditServiceBond(ctx context.Context, holder sdk.AccAddress, amount uint64, sourceModule string) error {
	return h.withTask().CreditServiceBond(ctx, holder, amount, sourceModule)
}

func (h StakebookHub) HasOpenServiceDuties(ctx context.Context, holder sdk.AccAddress) (bool, error) {
	return h.withTask().HasOpenServiceDuties(ctx, holder)
}

func (h StakebookHub) RealBondCoversDuties(ctx context.Context, holder sdk.AccAddress) (bool, error) {
	return h.withTask().RealBondCoversDuties(ctx, holder)
}

func (h StakebookHub) OnBootstrapChanged(ctx context.Context, holder sdk.AccAddress) error {
	return h.withTask().OnBootstrapChanged(ctx, holder)
}

// ProtocolFeeParts returns the parts of the protocol fee that go to the gateway
// and to the validators.
func (h StakebookHub) ProtocolFeeParts(ctx context.Context) (gatewayBps, validatorBps uint32, err error) {
	params, err := h.task.Params.Get(ctx)
	return params.Fee.GatewayFeeBps, params.Fee.ValidatorFeeBps, err
}

// HasOpenGatewayOrders fails until x/task keeps the orders of a gateway. Matured
// stake of a gateway then waits.
func (h StakebookHub) HasOpenGatewayOrders(ctx context.Context, gateway sdk.AccAddress, acceptedBefore uint64) (bool, error) {
	orders, ok := any(*h.task).(stakebooktypes.GatewayOrderView)
	if !ok {
		return false, errors.New("x/task does not keep the open orders of a gateway")
	}
	return orders.HasOpenGatewayOrders(ctx, gateway, acceptedBefore)
}
