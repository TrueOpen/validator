package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	minttypes "github.com/cosmos/cosmos-sdk/x/mint/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	"github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// The methods below are the ones x/custody calls. It checks a mint when a member
// proposes it and when the last one approves it, and MintFor checks it again when it runs.

// CheckMint refuses a mint that could not run now, one above what is left of the limit
// of the day included.
func (k Keeper) CheckMint(ctx context.Context, recipient string, amount uint64, depositReference string) error {
	if err := k.checkOpen(ctx); err != nil {
		return err
	}
	if amount == 0 {
		return types.ErrInvalidMint.Wrap("amount must be positive")
	}
	if err := types.ValidateDepositReference(depositReference); err != nil {
		return types.ErrInvalidMint.Wrap(err.Error())
	}
	if _, err := k.recipient(recipient); err != nil {
		return err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	limit, err := shared.ParseAmount(params.MintLimit)
	if err != nil {
		return err
	}
	if amount > limit {
		return types.ErrMintLimit.Wrapf("%d is above %d", amount, limit)
	}
	left, err := k.leftToday(ctx)
	if err != nil {
		return err
	}
	if amount > left {
		return types.ErrDailyLimit.Wrapf("%d is above %d, what is left of today", amount, left)
	}
	minted, err := k.MintByDeposit.Has(ctx, types.DepositKey(depositReference))
	if err != nil {
		return err
	}
	if minted {
		return types.ErrDepositMinted.Wrap(depositReference)
	}
	return nil
}

// CheckRemint does the same for a burn whose payment failed, and returns its amount.
// Neither limit refuses it, or a larger burn could never be put right. Instead x/custody
// lets every remint wait.
func (k Keeper) CheckRemint(ctx context.Context, burnSequence uint64) (amount uint64, err error) {
	if err := k.checkOpen(ctx); err != nil {
		return 0, err
	}
	burn, err := k.burn(ctx, burnSequence)
	if err != nil {
		return 0, err
	}
	if burn.Remint != nil {
		return 0, types.ErrBurnReminted.Wrapf("burn %d", burnSequence)
	}
	if _, err := k.recipient(burn.BurnerAddress); err != nil {
		return 0, err
	}
	return shared.ParseAmount(burn.Amount)
}

// checkOpen refuses while a member stopped the mints, and where a bridge has the supply.
func (k Keeper) checkOpen(ctx context.Context) error {
	if err := k.checkNoBridge(ctx); err != nil {
		return err
	}
	pause, err := k.Pause.Get(ctx)
	if err != nil {
		return err
	}
	if pause.Paused {
		return types.ErrPaused
	}
	return nil
}

func (k Keeper) checkNoBridge(ctx context.Context) error {
	bridged, err := k.deps.Hub.HasBridgeRoute(ctx)
	if err != nil {
		return err
	}
	if bridged {
		return types.ErrBridge
	}
	return nil
}

// treasury is the one module account that a mint may name. x/hub keeps books of it, so
// create enters the amount there too.
var treasury = authtypes.NewModuleAddress(hubtypes.TreasuryModuleName)

// The bank does not block these two accounts of modules. Coins minted to them are lost.
var govAccount, mintAccount = authtypes.NewModuleAddress(govtypes.ModuleName), authtypes.NewModuleAddress(minttypes.ModuleName)

func (k Keeper) recipient(value string) (sdk.AccAddress, error) {
	address, err := types.ParseAddress("recipient_address", value)
	if err != nil {
		return nil, types.ErrInvalidMint.Wrap(err.Error())
	}
	blocked := k.deps.Bank.BlockedAddr(address) || address.Equals(govAccount) || address.Equals(mintAccount)
	if blocked && !address.Equals(treasury) {
		return nil, types.ErrRecipient.Wrap(value)
	}
	return address, nil
}

// leftToday is what mints and remints may still create on this UTC day. A remint that
// waited may have gone above the limit.
func (k Keeper) leftToday(ctx context.Context) (uint64, error) {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return 0, err
	}
	limit, err := shared.ParseAmount(params.DailyMintLimit)
	if err != nil {
		return 0, err
	}
	usage, err := k.today(ctx)
	if err != nil {
		return 0, err
	}
	used, err := shared.ParseAmount(usage.Amount)
	if err != nil {
		return 0, err
	}
	return limit - min(used, limit), nil
}

// MintFor creates the coins of one approved mint.
func (k Keeper) MintFor(ctx context.Context, proposalID uint64, recipient string, amount uint64, depositReference string) error {
	if err := k.CheckMint(ctx, recipient, amount, depositReference); err != nil {
		return err
	}
	totals, err := k.Totals.Get(ctx)
	if err != nil {
		return err
	}
	if totals.Minted, err = types.Add(totals.Minted, amount); err != nil {
		return err
	}
	totals.MintCount++
	seconds, err := k.create(ctx, recipient, amount, totals)
	if err != nil {
		return err
	}
	mint := types.MintRecord{
		Sequence: totals.MintCount, DepositReference: depositReference, RecipientAddress: recipient, Amount: shared.NewAmount(amount),
		ProposalId: proposalID, Height: height(ctx), Time: seconds,
	}
	if err := k.storeMint(ctx, mint); err != nil {
		return err
	}
	return emit(ctx, &types.EventMinted{Mint: mint})
}

// RemintFor creates the amount of a burn again for the address that burned it.
func (k Keeper) RemintFor(ctx context.Context, proposalID, burnSequence uint64) (recipient string, amount uint64, err error) {
	if amount, err = k.CheckRemint(ctx, burnSequence); err != nil {
		return "", 0, err
	}
	burn, err := k.burn(ctx, burnSequence)
	if err != nil {
		return "", 0, err
	}
	totals, err := k.Totals.Get(ctx)
	if err != nil {
		return "", 0, err
	}
	if totals.Reminted, err = types.Add(totals.Reminted, amount); err != nil {
		return "", 0, err
	}
	totals.RemintCount++
	seconds, err := k.create(ctx, burn.BurnerAddress, amount, totals)
	if err != nil {
		return "", 0, err
	}
	burn.Remint = &types.BurnRemint{ProposalId: proposalID, Height: height(ctx), Time: seconds}
	if err := k.Burns.Set(ctx, burn.Sequence, burn); err != nil {
		return "", 0, err
	}
	return burn.BurnerAddress, amount, emit(ctx, &types.EventReminted{Burn: burn})
}

// create is the one place that creates coins. It returns the time of the block.
func (k Keeper) create(ctx context.Context, recipient string, amount uint64, totals types.IssuanceTotals) (uint64, error) {
	seconds, err := now(ctx)
	if err != nil {
		return 0, err
	}
	usage, err := k.today(ctx)
	if err != nil {
		return 0, err
	}
	if usage.Amount, err = types.Add(usage.Amount, amount); err != nil {
		return 0, err
	}
	if err := k.DayUsage.Set(ctx, usage); err != nil {
		return 0, err
	}
	if err := k.Totals.Set(ctx, totals); err != nil {
		return 0, err
	}
	to, err := k.recipient(recipient)
	if err != nil {
		return 0, err
	}
	coins := k.coins(ctx, amount)
	if err := k.deps.Bank.MintCoins(ctx, types.ModuleName, coins); err != nil {
		return 0, err
	}
	if err := k.payOut(ctx, to, amount, coins); err != nil {
		return 0, err
	}
	return seconds, k.CheckSupply(ctx)
}

func (k Keeper) payOut(ctx context.Context, to sdk.AccAddress, amount uint64, coins sdk.Coins) error {
	if !to.Equals(treasury) {
		return k.deps.Bank.SendCoinsFromModuleToAccount(ctx, types.ModuleName, to, coins)
	}
	if err := k.deps.Bank.SendCoinsFromModuleToModule(ctx, types.ModuleName, hubtypes.TreasuryModuleName, coins); err != nil {
		return err
	}
	return k.deps.Hub.CreditTreasuryMint(ctx, amount)
}

// PauseFor stops every mint and remint. Doing it twice keeps the first member and reason.
func (k Keeper) PauseFor(ctx context.Context, member, reason string) (changed bool, err error) {
	pause, err := k.Pause.Get(ctx)
	if err != nil || pause.Paused {
		return false, err
	}
	seconds, err := now(ctx)
	if err != nil {
		return false, err
	}
	if err := k.Pause.Set(ctx, types.IssuancePauseState{
		Paused: true, PausedByAddress: member, Reason: reason, PausedHeight: height(ctx), PausedTime: seconds,
	}); err != nil {
		return false, err
	}
	return true, emit(ctx, &types.EventIssuancePaused{PausedByAddress: member, Reason: reason})
}

// CheckResume refuses to resume what nobody stopped.
func (k Keeper) CheckResume(ctx context.Context) error {
	pause, err := k.Pause.Get(ctx)
	if err == nil && !pause.Paused {
		err = types.ErrNotPaused
	}
	return err
}

// ResumeFor allows mints again.
func (k Keeper) ResumeFor(ctx context.Context, proposalID uint64, reason string) error {
	if err := k.CheckResume(ctx); err != nil {
		return err
	}
	if err := k.Pause.Set(ctx, types.IssuancePauseState{}); err != nil {
		return err
	}
	return emit(ctx, &types.EventIssuanceResumed{ProposalId: proposalID, Reason: reason})
}

// CheckParams refuses limits that could not replace those of expectedVersion.
func (k Keeper) CheckParams(ctx context.Context, expectedVersion uint64, params types.IssuanceParamsV1) error {
	if err := params.Validate(); err != nil {
		return types.ErrInvalidParams.Wrap(err.Error())
	}
	meta, err := k.ParamsMeta.Get(ctx)
	if err != nil {
		return err
	}
	if meta.ParamsVersion != expectedVersion {
		return types.ErrParamsVersion.Wrapf("the version is %d, not %d", meta.ParamsVersion, expectedVersion)
	}
	return nil
}

// TightensParams reports whether params lower what can be minted now and raise nothing.
func (k Keeper) TightensParams(ctx context.Context, params types.IssuanceParamsV1) (bool, error) {
	current, err := k.Params.Get(ctx)
	if err != nil {
		return false, err
	}
	return current.Tightens(params)
}

// SetParamsFor replaces the limits.
func (k Keeper) SetParamsFor(ctx context.Context, proposalID, expectedVersion uint64, params types.IssuanceParamsV1) error {
	if err := k.CheckParams(ctx, expectedVersion, params); err != nil {
		return err
	}
	meta := types.IssuanceParamsMetaState{ParamsVersion: expectedVersion + 1, UpdatedHeight: height(ctx)}
	if err := k.Params.Set(ctx, params); err != nil {
		return err
	}
	if err := k.ParamsMeta.Set(ctx, meta); err != nil {
		return err
	}
	return emit(ctx, &types.EventIssuanceParamsUpdated{ParamsVersion: meta.ParamsVersion, ProposalId: proposalID, Params: params})
}

func height(ctx context.Context) uint64 { return uint64(sdk.UnwrapSDKContext(ctx).BlockHeight()) }
