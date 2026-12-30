package keeper

import (
	"cosmossdk.io/collections"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/task/types"
)

// penaltyStores are the stores of the penalty rules of verification fields 232-237.
// All of them are empty while those fields are zero.
type penaltyStores struct {
	// DayStart holds the first height known of each of the last UTC days; see
	// penaltyDayOf.
	DayStart collections.Map[uint64, uint64]
	// InferTimeouts counts the accepted orders a Worker did not finish.
	// InferPauseDue, (end of the pause, Worker), is derived from it.
	InferTimeouts collections.Map[types.AddrKey, types.InferTimeoutPauseState]
	InferPauseDue collections.KeySet[collections.Pair[uint64, types.AddrKey]]
	// WaitDue, (end of the wait, effect), is derived from the pending effects.
	WaitDue collections.KeySet[collections.Pair[uint64, uint64]]
	// VerifierWaitDue is WaitDue for the pending penalties of Verifiers.
	VerifierWaitDue collections.KeySet[collections.Pair[uint64, uint64]]
	// ExpiredHolds counts the holds of an account that nobody decided on in time.
	ExpiredHolds collections.Map[string, uint64]
	// MaterialPauses holds the stops after late audit material (fields 246-249).
	// MaterialPauseDue, (materialPauseDue, Worker), is derived from it.
	MaterialPauses   collections.Map[types.AddrKey, types.MaterialPauseState]
	MaterialPauseDue collections.KeySet[collections.Pair[uint64, types.AddrKey]]
	// FaultPauses holds the count and the pause of each operator and kind of fault
	// (field 252). FaultPauseDue, by faultPauseDue, and FaultPauseFaults, by the
	// heights of its faults, are derived from it.
	FaultPauses      collections.Map[faultPauseKey, types.FaultPauseState]
	FaultPauseDue    collections.KeySet[faultPauseAt]
	FaultPauseFaults collections.KeySet[faultPauseAt]
}

func newPenaltyStores(sb *collections.SchemaBuilder, cdc codec.Codec) penaltyStores {
	pauseAt := collections.TripleKeyCodec(collections.Uint64Key, types.AddrKeyCodec, collections.Uint32Key)
	return penaltyStores{
		DayStart:         collections.NewMap(sb, types.PenaltyDayStartKey, "penalty_day_start", collections.Uint64Key, collections.Uint64Value),
		InferTimeouts:    collections.NewMap(sb, types.PenaltyInferTimeoutKey, "penalty_infer_timeout", types.AddrKeyCodec, codec.CollValue[types.InferTimeoutPauseState](cdc)),
		InferPauseDue:    collections.NewKeySet(sb, types.PenaltyInferPauseDueKey, "penalty_infer_pause_due", collections.PairKeyCodec(collections.Uint64Key, types.AddrKeyCodec)),
		WaitDue:          collections.NewKeySet(sb, types.PenaltyWaitDueKey, "penalty_wait_due", collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key)),
		VerifierWaitDue:  collections.NewKeySet(sb, types.PenaltyVerifierWaitDueKey, "penalty_verifier_wait_due", collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key)),
		ExpiredHolds:     collections.NewMap(sb, types.PenaltyExpiredHoldsKey, "penalty_expired_holds", collections.StringKey, collections.Uint64Value),
		MaterialPauses:   collections.NewMap(sb, types.PenaltyMaterialPauseKey, "penalty_material_pause", types.AddrKeyCodec, codec.CollValue[types.MaterialPauseState](cdc)),
		MaterialPauseDue: collections.NewKeySet(sb, types.PenaltyMaterialPauseDue, "penalty_material_pause_due", collections.PairKeyCodec(collections.Uint64Key, types.AddrKeyCodec)),
		FaultPauses:      collections.NewMap(sb, types.PenaltyFaultPauseKey, "penalty_fault_pause", collections.PairKeyCodec(types.AddrKeyCodec, collections.Uint32Key), codec.CollValue[types.FaultPauseState](cdc)),
		FaultPauseDue:    collections.NewKeySet(sb, types.PenaltyFaultPauseDueKey, "penalty_fault_pause_due", pauseAt),
		FaultPauseFaults: collections.NewKeySet(sb, types.PenaltyFaultPauseFaultsKey, "penalty_fault_pause_faults", pauseAt),
	}
}
