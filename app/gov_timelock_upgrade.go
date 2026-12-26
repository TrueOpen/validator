package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
)

// endUntimelockedProposals is for the upgrade that adds the timelock. A proposal
// from before it never passed the check at submission, and x/gov would run its
// messages in the block it passes in. Every open proposal that the check refuses
// now ends as failed: its deposits go back and its votes are removed. It has to be
// submitted again inside MsgQueueTimelocked.
func (app *App) endUntimelockedProposals(ctx sdk.Context) error {
	guard := app.proposalTimelockDecorator()
	for _, queue := range []struct {
		rows  collections.Map[collections.Pair[time.Time, uint64], uint64]
		event string
	}{
		{app.GovKeeper.InactiveProposalsQueue, govtypes.EventTypeInactiveProposal},
		{app.GovKeeper.ActiveProposalsQueue, govtypes.EventTypeActiveProposal},
	} {
		var ids []uint64
		if err := queue.rows.Walk(ctx, nil, func(_ collections.Pair[time.Time, uint64], id uint64) (bool, error) {
			ids = append(ids, id)
			return false, nil
		}); err != nil {
			return err
		}
		for _, id := range ids {
			proposal, err := app.GovKeeper.Proposals.Get(ctx, id)
			if errors.Is(err, collections.ErrEncoding) {
				// This binary does not know one of its messages. x/gov fails such a
				// proposal itself when its time is over, without running anything.
				continue
			}
			if err != nil {
				return fmt.Errorf("proposal %d: %w", id, err)
			}
			refusal := guard.checkMessages(ctx, proposal.Messages, false)
			if refusal == nil {
				continue
			}
			if err := app.failProposal(ctx, proposal, refusal.Error()); err != nil {
				return fmt.Errorf("proposal %d: %w", id, err)
			}
			ctx.Logger().Info("open proposal ended: it would skip the timelock", "proposal", id, "reason", refusal.Error())
			ctx.EventManager().EmitEvent(sdk.NewEvent(queue.event,
				sdk.NewAttribute(govtypes.AttributeKeyProposalID, fmt.Sprint(id)),
				sdk.NewAttribute(govtypes.AttributeKeyProposalResult, govtypes.AttributeValueProposalFailed),
				sdk.NewAttribute(govtypes.AttributeKeyProposalLog, refusal.Error())))
		}
	}
	return nil
}

// failProposal closes an open proposal the way x/gov closes one whose messages
// failed, but returns every deposit.
func (app *App) failProposal(ctx context.Context, proposal govv1.Proposal, reason string) error {
	gov := app.GovKeeper
	if err := gov.RefundAndDeleteDeposits(ctx, proposal.Id); err != nil {
		return err
	}
	if err := gov.Votes.Clear(ctx, collections.NewPrefixedPairRange[uint64, sdk.AccAddress](proposal.Id)); err != nil {
		return err
	}
	// This takes it out of the queues. The proposal itself stays readable.
	if err := gov.DeleteProposal(ctx, proposal.Id); err != nil {
		return err
	}
	proposal.Status = govv1.StatusFailed
	proposal.FailedReason = reason
	return gov.SetProposal(ctx, proposal)
}
