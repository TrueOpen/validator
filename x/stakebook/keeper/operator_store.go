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

// Prefixes 55-62 of the operator range; 63 is free.
var (
	departureSumsPrefix       = collections.NewPrefix(55)
	departuresPrefix          = collections.NewPrefix(56)
	redelegationsByDestPrefix = collections.NewPrefix(57)
	redelegationQueuePrefix   = collections.NewPrefix(58)
	checkpointQueuePrefix     = collections.NewPrefix(59)
	slashJobsPrefix           = collections.NewPrefix(60)
	exitCursorKey             = collections.NewPrefix(61)
	operatorFloorsPrefix      = collections.NewPrefix(62)
)

type (
	// delegationKey is a delegator and a validator.
	delegationKey = collections.Pair[string, string]
	// checkpointKey is a delegator, a validator and an effective day.
	checkpointKey = collections.Triple[string, string, uint64]
	// departureKey is a validator, a start time and an id.
	departureKey = collections.Triple[string, uint64, uint64]
)

// OperatorStore holds the stakes of gateways and validators and the
// delegations to validators.
type OperatorStore struct {
	GatewayStakes        collections.Map[string, types.GatewayStake]
	ValidatorStakes      collections.Map[string, types.ValidatorStake]
	Delegations          collections.Map[delegationKey, types.Delegation]
	DelegationUnbondings collections.Map[delegationKey, types.DelegationUnbonding]
	AutoCompoundSettings collections.Map[roleKey, types.AutoCompoundSetting]
	// DelegationCheckpoints is keyed by delegator, validator and effective day.
	DelegationCheckpoints collections.Map[checkpointKey, types.DelegationCheckpoint]
	Redelegations         collections.Map[uint64, types.RedelegationEntry]

	// The rows below follow from the ones above and are rebuilt on import.

	// Departures lists what delegators moved away from a validator, by validator
	// and start time: what a slash for an earlier fault can still reach. An
	// unbonding has no destination validator. Only amount and the times of a
	// redelegation are kept current here.
	Departures collections.Map[departureKey, types.RedelegationEntry]
	// DepartureSums adds up the amounts of Departures (operator_departures.go).
	DepartureSums collections.Map[departureSumKey, uint64]
	// RedelegationsByDest is keyed by delegator, destination and id.
	RedelegationsByDest collections.KeySet[collections.Triple[string, string, uint64]]
	// RedelegationQueue is keyed by mature time and id.
	RedelegationQueue collections.KeySet[collections.Pair[uint64, uint64]]
	// CheckpointQueue lists the checkpoints not yet looked at for pruning, by
	// effective day, delegator and validator.
	CheckpointQueue collections.KeySet[collections.Triple[uint64, string, string]]

	// SlashJobs holds, by validator, the part of a slash that is still to be
	// taken from departed delegators (operator_slash.go). It lives for a few
	// blocks and is not exported.
	SlashJobs collections.Map[string, []byte]
	// ExitCursor is the last validator row compared with the consensus set. It is
	// not exported: a new chain begins at the first row.
	ExitCursor collections.Item[string]
	// OperatorFloors is the threshold a gateway or validator met, by address and
	// role (operator_floor.go).
	OperatorFloors collections.Map[roleKey, uint64]

	links *operatorLinks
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

		Departures: collections.NewMap(sb, departuresPrefix, "departures",
			collections.TripleKeyCodec(addressKey, collections.Uint64Key, collections.Uint64Key), codec.CollValue[types.RedelegationEntry](cdc)),
		DepartureSums: collections.NewMap(sb, departureSumsPrefix, "departure_sums",
			collections.QuadKeyCodec(addressKey, collections.Uint64Key, collections.Uint32Key, collections.Uint64Key), collections.Uint64Value),
		RedelegationsByDest: collections.NewKeySet(sb, redelegationsByDestPrefix, "redelegations_by_destination",
			collections.TripleKeyCodec(addressKey, addressKey, collections.Uint64Key)),
		RedelegationQueue: collections.NewKeySet(sb, redelegationQueuePrefix, "redelegation_queue",
			collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key)),
		CheckpointQueue: collections.NewKeySet(sb, checkpointQueuePrefix, "delegation_checkpoint_queue",
			collections.TripleKeyCodec(collections.Uint64Key, addressKey, addressKey)),
		SlashJobs:  collections.NewMap(sb, slashJobsPrefix, "operator_slash_jobs", addressKey, collections.BytesValue),
		ExitCursor: collections.NewItem(sb, exitCursorKey, "operator_exit_cursor", collections.StringValue),
		OperatorFloors: collections.NewMap(sb, operatorFloorsPrefix, "operator_floors",
			collections.PairKeyCodec(addressKey, collections.Uint32Key), collections.Uint64Value),

		links: &operatorLinks{},
	}
}

func (s OperatorStore) importOperators(ctx context.Context, gs types.GenesisState) error {
	if err := checkOperatorBook(gs); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "gateway_stakes", s.GatewayStakes, gs.GatewayStakes,
		func(v types.GatewayStake) string { return v.GatewayAddress }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "validator_stakes", s.ValidatorStakes, gs.ValidatorStakes,
		func(v types.ValidatorStake) string { return v.ValidatorAddress }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "delegations", s.Delegations, gs.Delegations,
		func(v types.Delegation) delegationKey {
			return collections.Join(v.DelegatorAddress, v.ValidatorAddress)
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "delegation_unbondings", s.DelegationUnbondings, gs.DelegationUnbondings,
		func(v types.DelegationUnbonding) delegationKey {
			return collections.Join(v.DelegatorAddress, v.ValidatorAddress)
		}); err != nil {
		return err
	}
	for _, row := range gs.DelegationUnbondings {
		for _, entry := range row.Entries {
			if err := s.setDeparture(ctx, unbondingDeparture(row.DelegatorAddress, row.ValidatorAddress, entry)); err != nil {
				return err
			}
		}
	}
	if err := modulekit.ImportRows(ctx, "delegation_checkpoints", s.DelegationCheckpoints, gs.DelegationCheckpoints,
		func(v types.DelegationCheckpoint) checkpointKey {
			return collections.Join3(v.DelegatorAddress, v.ValidatorAddress, v.EffectiveDay)
		}); err != nil {
		return err
	}
	for _, row := range gs.DelegationCheckpoints {
		if err := s.CheckpointQueue.Set(ctx, collections.Join3(row.EffectiveDay, row.DelegatorAddress, row.ValidatorAddress)); err != nil {
			return err
		}
	}
	if err := s.importFloors(ctx, gs.OperatorFloors); err != nil {
		return err
	}
	for i, entry := range gs.Redelegations {
		if exists, err := s.Redelegations.Has(ctx, entry.Id); err != nil {
			return err
		} else if exists {
			return types.ErrOperatorBook.Wrapf("redelegations[%d]: duplicate id %d", i, entry.Id)
		}
		if err := s.setRedelegation(ctx, entry); err != nil {
			return err
		}
	}
	return modulekit.ImportRows(ctx, "auto_compound_settings", s.AutoCompoundSettings, gs.AutoCompoundSettings,
		func(v types.AutoCompoundSetting) roleKey { return collections.Join(v.Address, uint32(v.Role)) })
}

// exportOperators writes the book as it stands. During the few blocks in which a
// large slash is still being applied, that leaves out the rest of it: the rows
// and the coins agree, and nobody is charged twice.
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
	if gs.OperatorFloors, err = s.exportFloors(ctx); err != nil {
		return err
	}
	gs.AutoCompoundSettings, err = modulekit.ExportRows(ctx, "auto_compound_settings", s.AutoCompoundSettings)
	return err
}

func unbondingDeparture(delegator, validator string, entry types.UnbondingEntry) types.RedelegationEntry {
	return types.RedelegationEntry{
		Id: entry.Id, DelegatorAddress: delegator, SourceValidatorAddress: validator,
		Amount: entry.Amount, StartTime: entry.StartTime, MatureTime: entry.MatureTime,
	}
}

func departureKeyOf(entry types.RedelegationEntry) departureKey {
	return collections.Join3(entry.SourceValidatorAddress, entry.StartTime, entry.Id)
}

// setRedelegation writes the entry and its index rows.
func (s OperatorStore) setRedelegation(ctx context.Context, entry types.RedelegationEntry) error {
	if err := s.Redelegations.Set(ctx, entry.Id, entry); err != nil {
		return err
	}
	if err := s.setDeparture(ctx, entry); err != nil {
		return err
	}
	if err := s.RedelegationsByDest.Set(ctx, collections.Join3(entry.DelegatorAddress, entry.DestinationValidatorAddress, entry.Id)); err != nil {
		return err
	}
	return s.RedelegationQueue.Set(ctx, collections.Join(entry.MatureTime, entry.Id))
}

func (s OperatorStore) removeRedelegation(ctx context.Context, entry types.RedelegationEntry) error {
	if err := s.Redelegations.Remove(ctx, entry.Id); err != nil {
		return err
	}
	if err := s.removeDeparture(ctx, departureKeyOf(entry)); err != nil {
		return err
	}
	if err := s.RedelegationsByDest.Remove(ctx, collections.Join3(entry.DelegatorAddress, entry.DestinationValidatorAddress, entry.Id)); err != nil {
		return err
	}
	return s.RedelegationQueue.Remove(ctx, collections.Join(entry.MatureTime, entry.Id))
}
