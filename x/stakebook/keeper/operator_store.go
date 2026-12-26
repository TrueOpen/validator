package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// OperatorStore holds the stakes of gateways and validators and the
// delegations to validators.
type OperatorStore struct {
	GatewayStakes        collections.Map[string, types.GatewayStake]
	ValidatorStakes      collections.Map[string, types.ValidatorStake]
	Delegations          collections.Map[collections.Pair[string, string], types.Delegation]
	DelegationUnbondings collections.Map[collections.Pair[string, string], types.DelegationUnbonding]
	AutoCompoundSettings collections.Map[roleKey, types.AutoCompoundSetting]
	// DelegationCheckpoints is keyed by delegator, validator and effective day.
	DelegationCheckpoints collections.Map[collections.Triple[string, string, uint64], types.DelegationCheckpoint]
	Redelegations         collections.Map[uint64, types.RedelegationEntry]
}

func newOperatorStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) OperatorStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	pairKey := collections.PairKeyCodec(addressKey, addressKey)
	return OperatorStore{
		GatewayStakes:        collections.NewMap(sb, types.GatewayStakesPrefix, "gateway_stakes", addressKey, codec.CollValue[types.GatewayStake](cdc)),
		ValidatorStakes:      collections.NewMap(sb, types.ValidatorStakesPrefix, "validator_stakes", addressKey, codec.CollValue[types.ValidatorStake](cdc)),
		Delegations:          collections.NewMap(sb, types.DelegationsPrefix, "delegations", pairKey, codec.CollValue[types.Delegation](cdc)),
		DelegationUnbondings: collections.NewMap(sb, types.DelegationUnbondingsPrefix, "delegation_unbondings", pairKey, codec.CollValue[types.DelegationUnbonding](cdc)),
		AutoCompoundSettings: collections.NewMap(sb, types.AutoCompoundPrefix, "auto_compound_settings",
			collections.PairKeyCodec(addressKey, collections.Uint32Key), codec.CollValue[types.AutoCompoundSetting](cdc)),
		DelegationCheckpoints: collections.NewMap(sb, types.DelegationCheckpointsPrefix, "delegation_checkpoints",
			collections.TripleKeyCodec(addressKey, addressKey, collections.Uint64Key), codec.CollValue[types.DelegationCheckpoint](cdc)),
		Redelegations: collections.NewMap(sb, types.RedelegationsPrefix, "redelegations", collections.Uint64Key, codec.CollValue[types.RedelegationEntry](cdc)),
	}
}

func (s OperatorStore) importOperators(ctx context.Context, gs types.GenesisState) error {
	if err := modulekit.ImportRows(ctx, "gateway_stakes", s.GatewayStakes, gs.GatewayStakes,
		func(v types.GatewayStake) string { return v.GatewayAddress }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "validator_stakes", s.ValidatorStakes, gs.ValidatorStakes,
		func(v types.ValidatorStake) string { return v.ValidatorAddress }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "delegations", s.Delegations, gs.Delegations,
		func(v types.Delegation) collections.Pair[string, string] {
			return collections.Join(v.DelegatorAddress, v.ValidatorAddress)
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "delegation_unbondings", s.DelegationUnbondings, gs.DelegationUnbondings,
		func(v types.DelegationUnbonding) collections.Pair[string, string] {
			return collections.Join(v.DelegatorAddress, v.ValidatorAddress)
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "delegation_checkpoints", s.DelegationCheckpoints, gs.DelegationCheckpoints,
		func(v types.DelegationCheckpoint) collections.Triple[string, string, uint64] {
			return collections.Join3(v.DelegatorAddress, v.ValidatorAddress, v.EffectiveDay)
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "redelegations", s.Redelegations, gs.Redelegations,
		func(v types.RedelegationEntry) uint64 { return v.Id }); err != nil {
		return err
	}
	return modulekit.ImportRows(ctx, "auto_compound_settings", s.AutoCompoundSettings, gs.AutoCompoundSettings,
		func(v types.AutoCompoundSetting) roleKey { return collections.Join(v.Address, uint32(v.Role)) })
}

func (s OperatorStore) exportOperators(ctx context.Context, gs *types.GenesisState) (err error) {
	if gs.GatewayStakes, err = modulekit.ExportRows(ctx, "gateway_stakes", s.GatewayStakes); err != nil {
		return err
	}
	if gs.ValidatorStakes, err = modulekit.ExportRows(ctx, "validator_stakes", s.ValidatorStakes); err != nil {
		return err
	}
	if gs.Delegations, err = modulekit.ExportRows(ctx, "delegations", s.Delegations); err != nil {
		return err
	}
	if gs.DelegationUnbondings, err = modulekit.ExportRows(ctx, "delegation_unbondings", s.DelegationUnbondings); err != nil {
		return err
	}
	if gs.DelegationCheckpoints, err = modulekit.ExportRows(ctx, "delegation_checkpoints", s.DelegationCheckpoints); err != nil {
		return err
	}
	if gs.Redelegations, err = modulekit.ExportRows(ctx, "redelegations", s.Redelegations); err != nil {
		return err
	}
	gs.AutoCompoundSettings, err = modulekit.ExportRows(ctx, "auto_compound_settings", s.AutoCompoundSettings)
	return err
}
