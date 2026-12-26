package app

import (
	"context"
	"errors"
	"fmt"

	sdkmath "cosmossdk.io/math"
	evidencetypes "cosmossdk.io/x/evidence/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	slashingkeeper "github.com/cosmos/cosmos-sdk/x/slashing/keeper"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	emissionkeeper "github.com/TrueOpen/node/x/emission/keeper"
	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	stakebookkeeper "github.com/TrueOpen/node/x/stakebook/keeper"
)

// EvidenceSlashingKeeper is the x/slashing x/evidence gets. x/evidence slashes a
// Validator only after it confirmed that it signed two blocks at one height, so
// this is where the native stake and the reward of the day are taken too.
//
// The x/staking slashing hook is not used: it carries no reason, and a Validator
// that was merely offline would lose its stake.
type EvidenceSlashingKeeper struct {
	slashingkeeper.Keeper
	staking   *stakingkeeper.Keeper
	stakebook stakebookkeeper.Keeper
	emission  emissionkeeper.Keeper
}

func ProvideEvidenceSlashingKeeper(slashing slashingkeeper.Keeper, staking *stakingkeeper.Keeper, stakebook stakebookkeeper.Keeper, emission emissionkeeper.Keeper) EvidenceSlashingKeeper {
	return EvidenceSlashingKeeper{Keeper: slashing, staking: staking, stakebook: stakebook, emission: emission}
}

// EvidenceSlashingKeeperBinding hands x/evidence the view above.
var EvidenceSlashingKeeperBinding = bindGuardedInterface[evidencetypes.SlashingKeeper, EvidenceSlashingKeeper]()

// SlashWithInfractionReason also punishes the Validator in the economic modules.
// Its removal from the consensus set must not depend on them, so their failure is
// logged and leaves nothing behind.
func (k EvidenceSlashingKeeper) SlashWithInfractionReason(ctx context.Context, consAddr sdk.ConsAddress, fraction sdkmath.LegacyDec, power, distributionHeight int64, infraction stakingtypes.Infraction) error {
	if err := k.Keeper.SlashWithInfractionReason(ctx, consAddr, fraction, power, distributionHeight, infraction); err != nil {
		return err
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	if infraction != stakingtypes.Infraction_INFRACTION_DOUBLE_SIGN || !k.stakebook.Enabled(sdkCtx) {
		return nil
	}
	validator, err := k.staking.GetValidatorByConsAddr(ctx, consAddr)
	if err != nil {
		return err
	}
	operator, err := k.staking.ValidatorAddressCodec().StringToBytes(validator.OperatorAddress)
	if err != nil {
		return err
	}
	signedAt := doubleSignTime(sdkCtx, consAddr, distributionHeight+sdk.ValidatorUpdateDelay)
	isolate := func(step string, run func(sdk.Context) error) {
		cacheCtx, write := sdkCtx.CacheContext()
		err := func() (err error) {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("panic: %v", r)
				}
			}()
			return run(cacheCtx)
		}()
		if err != nil {
			sdkCtx.Logger().Error("double sign: economic penalty failed", "step", step, "validator", validator.OperatorAddress, "error", err.Error())
			sdkCtx.EventManager().EmitEvent(sdk.NewEvent("double_sign_penalty_failed",
				sdk.NewAttribute("step", step), sdk.NewAttribute("validator", validator.OperatorAddress)))
			return
		}
		write()
	}
	isolate("stake", func(ctx sdk.Context) error {
		bps := fraction.MulInt64(10_000).TruncateInt64()
		_, err := k.stakebook.SlashValidatorStake(ctx, operator, uint32(bps), signedAt)
		return err
	})
	isolate("day_reward", func(ctx sdk.Context) error {
		_, err := k.emission.ForfeitDayReward(ctx, signedAt/86_400, operator, emissiontypes.RewardRole_REWARD_ROLE_VALIDATOR)
		// The reward of an older day is minted already and cannot be taken.
		if errors.Is(err, emissiontypes.ErrDayMatured) || errors.Is(err, emissiontypes.ErrDayNotFound) {
			return nil
		}
		return err
	})
	return nil
}

// doubleSignTime is the UNIX time of the block that was signed twice. The evidence
// of this block carries it. Without it the current time is used, which charges
// nobody who left in between.
func doubleSignTime(ctx sdk.Context, consAddr sdk.ConsAddress, height int64) uint64 {
	at := ctx.BlockTime()
	if info := ctx.CometInfo(); info != nil {
		reports := info.GetEvidence()
		for i := 0; i < reports.Len(); i++ {
			if report := reports.Get(i); report.Height() == height && consAddr.Equals(sdk.ConsAddress(report.Validator().Address())) {
				at = report.Time()
				break
			}
		}
	}
	return uint64(max(at.Unix(), 0))
}
