package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	evidencetypes "cosmossdk.io/x/evidence/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	consensustypes "github.com/cosmos/cosmos-sdk/x/consensus/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// EvidenceStakingKeeper is the x/staking view x/evidence gets.
//
// A Validator's row is deleted when its exit matures, and evidence against its
// key may still arrive. x/evidence means to ignore evidence against an unknown
// Validator and tests for a nil one, but x/staking answers with an error, which
// x/evidence returns from BeginBlock: every node then fails the same block.
type EvidenceStakingKeeper struct {
	*stakingkeeper.Keeper
}

func ProvideEvidenceStakingKeeper(staking *stakingkeeper.Keeper) EvidenceStakingKeeper {
	return EvidenceStakingKeeper{Keeper: staking}
}

// ValidatorByConsAddr returns a nil Validator and no error for an unknown key.
func (k EvidenceStakingKeeper) ValidatorByConsAddr(ctx context.Context, addr sdk.ConsAddress) (stakingtypes.ValidatorI, error) {
	validator, err := k.Keeper.ValidatorByConsAddr(ctx, addr)
	if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return nil, nil
	}
	return validator, err
}

// EvidenceStakingKeeperBinding hands x/evidence the view above.
var EvidenceStakingKeeperBinding = bindGuardedInterface[evidencetypes.StakingKeeper, EvidenceStakingKeeper]()

// evidenceSlowestBlockTime converts the evidence age limit in blocks to time.
// It is far slower than blocks are, because slow blocks are what makes
// evidence live longer than intended.
const evidenceSlowestBlockTime = time.Second

// validateEvidenceAge requires evidence to expire well before an exit matures.
//
// CometBFT drops evidence only when it is past both limits, so each must be at
// most two thirds of the unbonding time. A longer limit would let a Validator
// leave with its stake and still have evidence against it pending.
func validateEvidenceAge(evidence *cmtproto.EvidenceParams, unbonding time.Duration) error {
	if evidence == nil {
		return fmt.Errorf("consensus evidence params are missing")
	}
	limit := unbonding / 3 * 2
	if evidence.MaxAgeDuration > limit {
		return fmt.Errorf("evidence max_age_duration %s exceeds two thirds of the validator unbonding time (%s)", evidence.MaxAgeDuration, limit)
	}
	if evidence.MaxAgeNumBlocks > int64(limit/evidenceSlowestBlockTime) {
		return fmt.Errorf("evidence max_age_num_blocks %d exceeds two thirds of the validator unbonding time at one block per second (%d)",
			evidence.MaxAgeNumBlocks, int64(limit/evidenceSlowestBlockTime))
	}
	return nil
}

// checkProposedEvidenceAge refuses a proposal whose parameter changes would
// break validateEvidenceAge. Test chains may use any values.
//
// It looks at one proposal against the parameters in force, so two open
// proposals can still break the rule together. That costs a late punishment,
// not the chain: EvidenceStakingKeeper ignores a Validator that is gone.
func (r *governanceRuntime) checkProposedEvidenceAge(ctx context.Context, messages []sdk.Msg) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	var evidence *cmtproto.EvidenceParams
	var unbonding *time.Duration
	messages, err := withQueuedMessages(messages)
	if err != nil {
		return err
	}
	for _, message := range messages {
		switch change := message.(type) {
		case *consensustypes.MsgUpdateParams:
			evidence = change.Evidence
		case *stakingtypes.MsgUpdateParams:
			unbonding = &change.Params.UnbondingTime
		}
	}
	if evidence == nil && unbonding == nil || !shieldtypes.RequiresMainnetSafeguards(sdkCtx.ChainID()) {
		return nil
	}
	// The binary being replaced makes neither this check nor its reads.
	inForce, err := r.hubVersionAtLeast(ctx, fullStakeBurnHubVersion)
	if err != nil || !inForce {
		return err
	}
	if evidence == nil {
		evidence = sdkCtx.ConsensusParams().Evidence
	}
	if unbonding == nil {
		current, err := r.staking.UnbondingTime(ctx)
		if err != nil {
			return err
		}
		unbonding = &current
	}
	return validateEvidenceAge(evidence, *unbonding)
}

// withQueuedMessages adds what a proposal queues in x/timelock to its messages. Both
// parameter sets above can only be changed there.
func withQueuedMessages(messages []sdk.Msg) ([]sdk.Msg, error) {
	all := append([]sdk.Msg(nil), messages...)
	for _, message := range messages {
		queue, ok := message.(*timelocktypes.MsgQueueTimelocked)
		if !ok {
			continue
		}
		for i, packed := range queue.Messages {
			queued, ok := packed.GetCachedValue().(sdk.Msg)
			if !ok {
				return nil, fmt.Errorf("queued message %d is not decoded", i)
			}
			all = append(all, queued)
		}
	}
	return all, nil
}
