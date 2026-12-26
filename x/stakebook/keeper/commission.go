package keeper

import (
	"context"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// EditCommission sets a validator's commission. An increase applies after
// commission_notice_days, a decrease at once. A day's rewards use the commission
// in force when the day began.
func (m *msgServer) EditCommission(ctx context.Context, req *types.MsgEditCommission) (*types.MsgEditCommissionResponse, error) {
	k := m.k
	if !k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	if _, err := k.operatorAddress("validator_address", req.ValidatorAddress); err != nil {
		return nil, err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	if req.CommissionBps < params.MinCommissionBps || req.CommissionBps > params.MaxCommissionBps {
		return nil, types.ErrCommission.Wrapf("commission_bps must be in [%d, %d]", params.MinCommissionBps, params.MaxCommissionBps)
	}
	now, err := operatorNow(ctx)
	if err != nil {
		return nil, err
	}
	book, found, err := k.loadValidator(ctx, req.ValidatorAddress)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, types.ErrOperatorStake.Wrapf("%s has no validator stake", req.ValidatorAddress)
	}
	row := settledCommission(book.row, params, now)
	old := row.CommissionBps
	pending := row.PendingCommissionTime != 0
	switch {
	case pending && req.CommissionBps == row.PendingCommissionBps:
		// The same announcement again must not start its notice anew.
		return &types.MsgEditCommissionResponse{EffectiveTime: row.PendingCommissionTime, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP}, nil
	case !pending && req.CommissionBps == old:
		return &types.MsgEditCommissionResponse{EffectiveTime: now, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP}, nil
	}
	effective := now
	row.PendingCommissionBps, row.PendingCommissionTime = 0, 0
	if req.CommissionBps > old && params.CommissionNoticeDays > 0 {
		effective = now + uint64(params.CommissionNoticeDays)*operatorDaySeconds
		row.PendingCommissionBps, row.PendingCommissionTime = req.CommissionBps, effective
	} else {
		row.CommissionBps = req.CommissionBps
	}
	book.row = row
	if err := k.saveValidator(ctx, book); err != nil {
		return nil, err
	}
	if err := emitOperatorEvent(ctx, &types.EventCommissionEdited{
		ValidatorAddress: req.ValidatorAddress, OldCommissionBps: old, NewCommissionBps: req.CommissionBps, EffectiveTime: effective,
	}); err != nil {
		return nil, err
	}
	return &types.MsgEditCommissionResponse{EffectiveTime: effective, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, nil
}
