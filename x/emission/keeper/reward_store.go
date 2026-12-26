package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/emission/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// RewardStore follows the rewards of closed days until they are paid, and the
// validators' part of order fees.
type RewardStore struct {
	BuilderPayees         collections.Map[uint32, types.BuilderPayee]
	RewardBalances        collections.Map[collections.Triple[uint64, string, uint32], types.RewardBalance]
	RewardSweeps          collections.Map[uint32, types.RewardSweepState]
	ValidatorDayRewards   collections.Map[collections.Pair[uint64, string], types.ValidatorDayReward]
	RewardClaimCursors    collections.Map[collections.Pair[string, string], types.RewardClaimCursor]
	ValidatorCashPool     collections.Item[types.ValidatorCashPoolState]
	ValidatorCashBalances collections.Map[string, types.ValidatorCashBalance]
}

func newRewardStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) RewardStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	return RewardStore{
		BuilderPayees: collections.NewMap(sb, types.BuilderPayeesPrefix, "builder_payees", collections.Uint32Key, codec.CollValue[types.BuilderPayee](cdc)),
		RewardBalances: collections.NewMap(sb, types.RewardBalancesPrefix, "reward_balances",
			collections.TripleKeyCodec(collections.Uint64Key, addressKey, collections.Uint32Key), codec.CollValue[types.RewardBalance](cdc)),
		RewardSweeps: collections.NewMap(sb, types.RewardSweepsPrefix, "reward_sweeps", collections.Uint32Key, codec.CollValue[types.RewardSweepState](cdc)),
		ValidatorDayRewards: collections.NewMap(sb, types.ValidatorDayRewardsPrefix, "validator_day_rewards",
			collections.PairKeyCodec(collections.Uint64Key, addressKey), codec.CollValue[types.ValidatorDayReward](cdc)),
		RewardClaimCursors: collections.NewMap(sb, types.RewardClaimCursorsPrefix, "reward_claim_cursors",
			collections.PairKeyCodec(addressKey, addressKey), codec.CollValue[types.RewardClaimCursor](cdc)),
		ValidatorCashPool:     collections.NewItem(sb, types.ValidatorCashPoolKey, "validator_cash_pool", codec.CollValue[types.ValidatorCashPoolState](cdc)),
		ValidatorCashBalances: collections.NewMap(sb, types.ValidatorCashBalancesPrefix, "validator_cash_balances", addressKey, codec.CollValue[types.ValidatorCashBalance](cdc)),
	}
}

func (s RewardStore) importRewards(ctx context.Context, gs types.GenesisState) error {
	if err := modulekit.ImportRows(ctx, "builder_payees", s.BuilderPayees, gs.BuilderPayees,
		func(v types.BuilderPayee) uint32 { return uint32(v.Category) }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "reward_balances", s.RewardBalances, gs.RewardBalances,
		func(v types.RewardBalance) collections.Triple[uint64, string, uint32] {
			return collections.Join3(v.Day, v.PayeeAddress, uint32(v.Role))
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "reward_sweeps", s.RewardSweeps, gs.RewardSweeps,
		func(v types.RewardSweepState) uint32 { return uint32(v.Kind) }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "validator_day_rewards", s.ValidatorDayRewards, gs.ValidatorDayRewards,
		func(v types.ValidatorDayReward) collections.Pair[uint64, string] {
			return collections.Join(v.Day, v.ValidatorAddress)
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "reward_claim_cursors", s.RewardClaimCursors, gs.RewardClaimCursors,
		func(v types.RewardClaimCursor) collections.Pair[string, string] {
			return collections.Join(v.DelegatorAddress, v.ValidatorAddress)
		}); err != nil {
		return err
	}
	if err := s.ValidatorCashPool.Set(ctx, gs.ValidatorCashPool); err != nil {
		return err
	}
	return modulekit.ImportRows(ctx, "validator_cash_balances", s.ValidatorCashBalances, gs.ValidatorCashBalances,
		func(v types.ValidatorCashBalance) string { return v.ValidatorAddress })
}

func (s RewardStore) exportRewards(ctx context.Context, gs *types.GenesisState) (err error) {
	if gs.BuilderPayees, err = modulekit.ExportRows(ctx, "builder_payees", s.BuilderPayees); err != nil {
		return err
	}
	if gs.RewardBalances, err = modulekit.ExportRows(ctx, "reward_balances", s.RewardBalances); err != nil {
		return err
	}
	if gs.RewardSweeps, err = modulekit.ExportRows(ctx, "reward_sweeps", s.RewardSweeps); err != nil {
		return err
	}
	if gs.ValidatorDayRewards, err = modulekit.ExportRows(ctx, "validator_day_rewards", s.ValidatorDayRewards); err != nil {
		return err
	}
	if gs.RewardClaimCursors, err = modulekit.ExportRows(ctx, "reward_claim_cursors", s.RewardClaimCursors); err != nil {
		return err
	}
	if gs.ValidatorCashPool, err = s.ValidatorCashPool.Get(ctx); err != nil {
		return err
	}
	gs.ValidatorCashBalances, err = modulekit.ExportRows(ctx, "validator_cash_balances", s.ValidatorCashBalances)
	return err
}
