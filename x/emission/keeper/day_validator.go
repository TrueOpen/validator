package keeper

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"cosmossdk.io/collections"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// noModel is the model key of the VALIDATOR rows of DayPayeeWeights.
var noModel = modelKey(make([]byte, 32), 0)

func validatorWeightKey(day uint64, validator string) collections.Quad[uint64, ModelKey, string, uint32] {
	return collections.Join4(day, noModel, validator, uint32(types.RewardRole_REWARD_ROLE_VALIDATOR))
}

func (k Keeper) validatorStakes() (types.ValidatorStakeKeeper, bool) {
	source, ok := k.stakebookKeeper.(types.ValidatorStakeKeeper)
	return source, ok
}

// openValidatorRows writes the stake every validator has at the start of the
// day. It runs again on the next block when it fails, and never for a later day.
func (k Keeper) openValidatorRows(ctx context.Context) error {
	due, err := optional(ctx, k.ValidatorRowsDue)
	if err != nil || due == nil {
		return err
	}
	if err := k.ValidatorRowsDue.Remove(ctx); err != nil {
		return err
	}
	source, ok := k.validatorStakes()
	if !ok {
		return nil
	}
	record, err := k.openDay(ctx)
	if err != nil {
		return err
	}
	if record.Day != *due {
		return nil
	}
	validators, err := source.RewardValidators(ctx)
	if err != nil {
		return err
	}
	for _, validator := range validators {
		if err := k.openValidatorRow(ctx, source, record.Day, validator); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) openValidatorRow(ctx context.Context, source types.ValidatorStakeKeeper, day uint64, validator sdk.AccAddress) error {
	address, err := k.addressCodec.BytesToString(validator)
	if err != nil {
		return err
	}
	self, delegated, shares, commission, err := source.ValidatorDaySnapshot(ctx, validator)
	if err != nil {
		return err
	}
	if _, err := types.ParseInteger(shares); err != nil {
		return fmt.Errorf("total shares of %s: %w", address, err)
	}
	if _, err := types.DelegatorPart(0, self, delegated, commission); err != nil {
		return fmt.Errorf("stake of %s: %w", address, err)
	}
	weighted, err := source.ValidatorWeightedStake(ctx, validator)
	if err != nil {
		return err
	}
	if err := k.ValidatorDayRewards.Set(ctx, collections.Join(day, address), types.ValidatorDayReward{
		Day: day, ValidatorAddress: address, CommissionBps: commission,
		SelfStake: shared.NewAmount(self), DelegatedTotal: shared.NewAmount(delegated), TotalShares: shares,
		WeightedStake: shared.NewAmount(weighted),
		MintedAmount:  zeroAmount, DelegatorMinted: zeroAmount, CashAmount: zeroAmount, DelegatorCash: zeroAmount,
		DelegatorMintedClaimed: zeroAmount, DelegatorCashClaimed: zeroAmount, MintedEqualAmount: zeroAmount, CashEqualAmount: zeroAmount,
	}); err != nil {
		return err
	}
	if err := k.DayPayeeWeights.Set(ctx, validatorWeightKey(day, address), types.DayPayeeWeight{
		Day: day, ModelId: noModel.K1(), PayeeAddress: address, Role: types.RewardRole_REWARD_ROLE_VALIDATOR, StakeWeight: "0",
	}); err != nil {
		return err
	}
	return k.indexPayee(ctx, day, address, types.RewardRole_REWARD_ROLE_VALIDATOR)
}

// CreditValidatorCash books the validators' part of an order fee. The caller has
// moved the coins to the validator cash account in the same store branch, and
// must undo that when this fails.
func (k Keeper) CreditValidatorCash(ctx context.Context, amount uint64) error {
	if !k.Enabled(ctx) {
		return types.ErrDisabled
	}
	if amount == 0 {
		return nil
	}
	pool, err := k.ValidatorCashPool.Get(ctx)
	if err != nil {
		return err
	}
	if err := addToAmount(&pool.Balance, amount); err != nil {
		return err
	}
	// The day only shows the total. The payment must not depend on it.
	record, err := k.openDay(ctx)
	switch {
	case errors.Is(err, types.ErrDayNotOpen):
	case err != nil:
		return err
	default:
		if err := addToAmount(&record.ValidatorCashAmount, amount); err != nil {
			return err
		}
		if err := k.DayRecords.Set(ctx, record.Day, record); err != nil {
			return err
		}
	}
	return k.ValidatorCashPool.Set(ctx, pool)
}

// creditBlockSigners counts the signatures of the previous block and divides
// the fees that block collected among its signers. A block carries the signatures of the
// one before it, so the newest open day is still the day they belong to; it
// runs before a new day opens.
func (k Keeper) creditBlockSigners(ctx context.Context) error {
	source, ok := k.validatorStakes()
	if !ok {
		return nil
	}
	record, found, err := k.latestDay(ctx)
	if err != nil || !found || record.Status != types.DayStatus_DAY_STATUS_OPEN {
		return err
	}
	var signers []types.ValidatorDayReward
	seen := map[string]bool{}
	for _, vote := range sdk.UnwrapSDKContext(ctx).VoteInfos() {
		if vote.BlockIdFlag != cmtproto.BlockIDFlagCommit {
			continue
		}
		validator, eligible, err := source.RewardSigner(ctx, vote.Validator.Address)
		if err != nil {
			return err
		}
		if !eligible {
			continue
		}
		address, err := k.addressCodec.BytesToString(validator)
		if err != nil {
			return err
		}
		if seen[address] {
			continue
		}
		seen[address] = true
		row, err := k.ValidatorDayRewards.Get(ctx, collections.Join(record.Day, address))
		if errors.Is(err, collections.ErrNotFound) {
			continue // joined during the day
		}
		if err != nil {
			return err
		}
		weight, err := k.DayPayeeWeights.Get(ctx, validatorWeightKey(record.Day, address))
		if err != nil {
			return err
		}
		weight.Weight++
		if err := k.DayPayeeWeights.Set(ctx, validatorWeightKey(record.Day, address), weight); err != nil {
			return err
		}
		signers = append(signers, row)
	}
	return k.divideCash(ctx, record, signers)
}

func (k Keeper) divideCash(ctx context.Context, record types.DayRecord, signers []types.ValidatorDayReward) error {
	pool, err := k.ValidatorCashPool.Get(ctx)
	if err != nil {
		return err
	}
	balance, err := shared.ParseAmount(pool.Balance)
	if err != nil {
		return err
	}
	if balance == 0 || len(signers) == 0 {
		return nil
	}
	stakes, totalStake := make([]*big.Int, len(signers)), new(big.Int)
	for i, signer := range signers {
		stake, err := shared.ParseAmount(signer.WeightedStake)
		if err != nil {
			return err
		}
		stakes[i] = new(big.Int).SetUint64(stake)
		totalStake.Add(totalStake, stakes[i])
	}
	equalPool, stakePool, err := types.SplitValidatorIncome(balance, record.Params.ValidatorEqualShareBps)
	if err != nil {
		return err
	}
	if totalStake.Sign() == 0 {
		equalPool, stakePool = balance, 0
	}
	equal, paid := equalPool/uint64(len(signers)), uint64(0)
	for i, row := range signers {
		stake, err := types.ShareOfBig(stakePool, stakes[i], totalStake)
		if err != nil {
			return err
		}
		if err := k.creditCash(ctx, row, equal, stake); err != nil {
			return err
		}
		paid += equal + stake
	}
	if paid == 0 {
		return nil
	}
	if err := k.ValidatorCashPool.Set(ctx, types.ValidatorCashPoolState{Balance: shared.NewAmount(balance - paid)}); err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventValidatorCashCredited{
		Day: record.Day, Amount: shared.NewAmount(paid), ValidatorCount: uint32(len(signers)),
	})
}

// creditCash books one validator's cash of one block. The delegators' part is
// recomputed from the totals of the day, so many small blocks do not round it
// away, and the validator can claim the rest now.
func (k Keeper) creditCash(ctx context.Context, row types.ValidatorDayReward, equal, stake uint64) error {
	if equal+stake == 0 {
		return nil
	}
	if err := addToAmount(&row.CashAmount, equal+stake); err != nil {
		return err
	}
	if err := addToAmount(&row.CashEqualAmount, equal); err != nil {
		return err
	}
	delegators, err := delegatorPartOf(row, row.CashAmount, row.CashEqualAmount)
	if err != nil {
		return err
	}
	before, err := shared.ParseAmount(row.DelegatorCash)
	if err != nil {
		return err
	}
	if delegators < before || delegators-before > equal+stake {
		return fmt.Errorf("delegator cash of %s moved from %d to %d", row.ValidatorAddress, before, delegators)
	}
	row.DelegatorCash = shared.NewAmount(delegators)
	if err := k.ValidatorDayRewards.Set(ctx, collections.Join(row.Day, row.ValidatorAddress), row); err != nil {
		return err
	}
	own := equal + stake - (delegators - before)
	if own == 0 {
		return nil
	}
	account, err := k.ValidatorCashBalances.Get(ctx, row.ValidatorAddress)
	if errors.Is(err, collections.ErrNotFound) {
		account, err = types.ValidatorCashBalance{ValidatorAddress: row.ValidatorAddress, Amount: zeroAmount}, nil
	}
	if err != nil {
		return err
	}
	if err := addToAmount(&account.Amount, own); err != nil {
		return err
	}
	return k.ValidatorCashBalances.Set(ctx, row.ValidatorAddress, account)
}

// delegatorPartOf is the delegators' part of total, of which equal belongs to
// the validator alone.
func delegatorPartOf(row types.ValidatorDayReward, total, equal shared.Amount) (uint64, error) {
	shares, err := types.ParseInteger(row.TotalShares)
	if err != nil || shares.Sign() == 0 {
		return 0, err
	}
	var values [4]uint64
	for i, amount := range []shared.Amount{total, equal, row.SelfStake, row.DelegatedTotal} {
		if values[i], err = shared.ParseAmount(amount); err != nil {
			return 0, err
		}
	}
	if values[1] > values[0] {
		return 0, fmt.Errorf("equal part %d exceeds the total %d", values[1], values[0])
	}
	return types.DelegatorPart(values[0]-values[1], values[2], values[3], row.CommissionBps)
}

// validatorDayRows returns the validator rows of a day by address.
func (k Keeper) validatorDayRows(ctx context.Context, day uint64) (rows []types.ValidatorDayReward, err error) {
	err = k.ValidatorDayRewards.Walk(ctx, collections.NewPrefixedPairRange[uint64, string](day), func(_ collections.Pair[uint64, string], row types.ValidatorDayReward) (bool, error) {
		rows = append(rows, row)
		return false, nil
	})
	return rows, err
}

// validatorWeights are the validator weights of one day, in the order of rows.
type validatorWeights struct {
	rows       []types.ValidatorDayReward
	weights    []types.DayPayeeWeight
	stakes     []*big.Int
	total      uint64
	totalStake *big.Int
}

func (k Keeper) loadValidatorWeights(ctx context.Context, day uint64) (validatorWeights, error) {
	all, err := k.validatorDayRows(ctx, day)
	if err != nil {
		return validatorWeights{}, err
	}
	loaded := validatorWeights{totalStake: new(big.Int)}
	for _, row := range all {
		weight, err := k.DayPayeeWeights.Get(ctx, validatorWeightKey(day, row.ValidatorAddress))
		if errors.Is(err, collections.ErrNotFound) {
			continue
		}
		if err != nil {
			return loaded, err
		}
		stake, err := shared.ParseAmount(row.WeightedStake)
		if err != nil {
			return loaded, err
		}
		product := new(big.Int).SetUint64(weight.Weight)
		product.Mul(product, new(big.Int).SetUint64(stake))
		weight.StakeWeight = product.String()
		loaded.rows = append(loaded.rows, row)
		loaded.weights = append(loaded.weights, weight)
		loaded.stakes = append(loaded.stakes, product)
		loaded.total += weight.Weight
		loaded.totalStake.Add(loaded.totalStake, product)
	}
	return loaded, nil
}

// splitValidatorPool writes what each validator and its delegators earn of the
// day's minted pool and returns the sum.
func (k Keeper) splitValidatorPool(ctx context.Context, pool uint64, equalShareBps uint32, v validatorWeights) (uint64, error) {
	if v.total == 0 {
		return 0, nil
	}
	equalPool, stakePool, err := types.SplitValidatorIncome(pool, equalShareBps)
	if err != nil {
		return 0, err
	}
	if v.totalStake.Sign() == 0 {
		equalPool, stakePool = pool, 0
	}
	assigned := uint64(0)
	for i, row := range v.rows {
		equal, err := types.ShareOf(equalPool, v.weights[i].Weight, v.total)
		if err != nil {
			return 0, err
		}
		stake, err := types.ShareOfBig(stakePool, v.stakes[i], v.totalStake)
		if err != nil {
			return 0, err
		}
		row.MintedEqualAmount, row.MintedAmount = shared.NewAmount(equal), shared.NewAmount(equal+stake)
		delegators, err := delegatorPartOf(row, row.MintedAmount, row.MintedEqualAmount)
		if err != nil {
			return 0, err
		}
		row.DelegatorMinted = shared.NewAmount(delegators)
		if err := k.ValidatorDayRewards.Set(ctx, collections.Join(row.Day, row.ValidatorAddress), row); err != nil {
			return 0, err
		}
		if err := k.DayPayeeWeights.Set(ctx, validatorWeightKey(row.Day, row.ValidatorAddress), v.weights[i]); err != nil {
			return 0, err
		}
		assigned += equal + stake
	}
	return assigned, nil
}
