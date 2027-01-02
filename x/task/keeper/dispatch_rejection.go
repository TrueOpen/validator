package keeper

import (
	"context"
	"errors"
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/task/types"
)

var errDispatchBatchDependency = errors.New("an earlier Session sequence was rejected in this batch")

func dispatchBatchDependency(rejected map[string]uint64, order types.TaskOrderV3) error {
	if first, found := rejected[string(order.SessionId)]; found && order.OrderSequence > first {
		return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_CONFLICT, errDispatchBatchDependency)
	}
	return nil
}

// refusalBehindRejected says why the Worker of an order could not have taken it, if that
// excludes its ticket from compensation without a fault: the order itself is refused for
// the one before it, in the same transaction or out of turn. The caller drops what this
// wrote. It takes one of the rules that know such refusals, or a Worker that stopped its
// orders; otherwise nothing is counted.
func (k Keeper) refusalBehindRejected(ctx context.Context, entry *types.DispatchEntryV1, authority hubtypes.DispatchBuilderAuthority, params types.TaskParamsV1, height uint64, identity [32]byte) (refusal, err error) {
	if !params.Dispatch.UnbondingClaimExclusionOn(height) && !params.Verification.TimeoutFaultsRecordedOnly() && !params.Verification.FreezeOn() && !linkedRefusalOn(params) && !k.stoppedByItself(ctx, entry) {
		return nil, nil
	}
	_, _, _, err = k.planDispatchRecord(ctx, entry, authority, params, height, identity, true)
	if err == nil {
		worker, keyErr := k.v1WorkerKey(entry.WinnerTicket.Target.OperatorAddress)
		if keyErr != nil {
			return nil, keyErr
		}
		_, err = k.watchDispatch(ctx, worker, entry.WinnerTicket.Target.OperatorAddress, params)
	}
	if err == nil && linkedRefusalOn(params) {
		return k.linkedBehindRejected(ctx, entry, params, height)
	}
	if err == nil || excludedWithoutFault(err) {
		return err, nil
	}
	if _, business := dispatchRejectionCode(err); business {
		return nil, nil
	}
	return nil, err
}

// stoppedByItself reads, without gas, whether the Worker an entry names asked for a stop.
func (k Keeper) stoppedByItself(ctx context.Context, entry *types.DispatchEntryV1) bool {
	target := entry.WinnerTicket.Target
	if target == nil {
		return false
	}
	raw, _, err := k.canonicalAddress("winner_operator", target.OperatorAddress)
	if err != nil {
		return false
	}
	bond, found := k.hubKeeper.GetServiceBond(sdkContextFrom(withoutGas(ctx)), sdk.AccAddress(raw), 1, false)
	return found && pausedByItself(bond)
}

// excludedWithoutFault reports a refusal for a stop of the Worker, its own unbonding,
// the orders it has open during a freeze or its link to the Verifiers of the pair.
func excludedWithoutFault(err error) bool {
	var limit *freezeLimitError
	if errors.As(err, &limit) || refusedForLink(err) {
		return true
	}
	var ineligible *dispatchWinnerIneligibleError
	return errors.As(err, &ineligible) && ineligible.receiptOnly &&
		(refusedForPause(err) || ineligible.reason == types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_UNBONDING)
}

func stickyMismatch(err error) bool {
	code, _ := dispatchRejectionCode(err)
	return code == types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_STICKY_MISMATCH
}

// outOfTurn reports a refusal that says nothing about the Worker: the order does not go
// on from the last one of its Session, as when that one was refused.
func outOfTurn(err error) bool {
	code, _ := dispatchRejectionCode(err)
	return stickyMismatch(err) || code == types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_SEQUENCE_NOT_NEXT
}

// dispatchRejection is a business failure isolated to one batch item. Store and
// invariant failures retain their original errors and abort the enclosing Msg.
type dispatchRejection struct {
	code  types.DispatchRejectCodeV1
	cause error
}

func (e *dispatchRejection) Error() string { return fmt.Sprintf("%s: %v", e.code, e.cause) }
func (e *dispatchRejection) Unwrap() error { return e.cause }

func rejectDispatch(code types.DispatchRejectCodeV1, cause error) error {
	return &dispatchRejection{code: code, cause: cause}
}

func dispatchRejectionCode(err error) (types.DispatchRejectCodeV1, bool) {
	var rejected *dispatchRejection
	if errors.As(err, &rejected) {
		return rejected.code, true
	}
	switch {
	case errors.Is(err, types.ErrSessionKeyInvalid):
		return types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_SESSION_KEY_INVALID, true
	case errors.Is(err, types.ErrSessionKeyExpired):
		return types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_SESSION_KEY_EXPIRED, true
	case errors.Is(err, types.ErrSessionKeySpendCapExceeded):
		return types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_SESSION_KEY_SPEND_CAP_EXCEEDED, true
	}
	return types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_UNSPECIFIED, false
}
