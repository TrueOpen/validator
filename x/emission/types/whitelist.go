package types

import (
	"bytes"
	"context"
	"fmt"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"

	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// Error codes 40-49 belong to the whitelist and the model gate.
var (
	ErrInvalidWhitelistEntry = errorsmod.Register(ModuleName, 40, "invalid whitelist entry")
	ErrInvalidSubsidyPayer   = errorsmod.Register(ModuleName, 41, "invalid subsidy payer")
	ErrWhitelistFull         = errorsmod.Register(ModuleName, 42, "the whitelist or the subsidy payer list is full")
	ErrModelGate             = errorsmod.Register(ModuleName, 43, "model gate")
)

// Store prefixes 51-63 belong to the model gate.
var (
	ModelGateSamplesPrefix  = collections.NewPrefix(51)
	ModelGateTotalsPrefix   = collections.NewPrefix(52)
	ModelGateScanKey        = collections.NewPrefix(53)
	ModelGateReadingsPrefix = collections.NewPrefix(54)
	ModelGateSeenPrefix     = collections.NewPrefix(55)
	ModelGateLastPrefix     = collections.NewPrefix(56)
	ModelGateOpenedKey      = collections.NewPrefix(57)
	ModelGateRetryKey       = collections.NewPrefix(58)
)

// Events of the model gate. The wire package has no typed ones for them.
const (
	// EventTypeModelGateFailed reports a step of the gate that failed. The gate
	// keeps the readings it has.
	EventTypeModelGateFailed = "model_gate_failed"
	// EventTypeModelGateSampleReused reports a model that closes a day with the
	// sample of an earlier day, because the pool could not be read on the day.
	EventTypeModelGateSampleReused = "model_gate_sample_reused"
	// EventTypeModelGateUnsampled reports a model without any sample, on the day
	// or before it. None of its flow counts.
	EventTypeModelGateUnsampled = "model_gate_unsampled"

	AttributeKeyStep           = "step"
	AttributeKeyDay            = "day"
	AttributeKeySampleDay      = "sample_day"
	AttributeKeyModelID        = "model_id"
	AttributeKeyProfileVersion = "profile_version"
)

const (
	// MaxWhitelistEntries bounds the block work of the model gate. An entry is
	// never deleted, so it counts the disabled ones too.
	MaxWhitelistEntries = 512
	// MaxSubsidyPayers bounds the answer of the SubsidyPayers query.
	MaxSubsidyPayers = 1_000
	// MaxModelGateMembers bounds the pool members read for one snapshot.
	MaxModelGateMembers = 4_096
	// ModelGatePercentileBps is the preset of the part of a day, in basis points,
	// that a low pool may last without deciding the day: the gate uses the 10th
	// percentile of the day, weighted by time. It belongs into EmissionParamsV1,
	// which has no field for it yet.
	ModelGatePercentileBps = uint64(1_000)

	maxCapMultiplierBps = uint32(1_000_000)
)

// HubBondKeeper reads the bond of an operator from x/hub.
type HubBondKeeper interface {
	GetServiceBondState(ctx context.Context, operatorAddress string) (hubtypes.ServiceBondState, error)
	// CommittedServiceBond is the bond of an operator with what it is unbonding and its
	// bootstrap funds.
	CommittedServiceBond(ctx context.Context, operatorAddress string) (uint64, error)
}

// HubPoolKeeper is what the model gate reads from x/hub.
type HubPoolKeeper interface {
	HubBondKeeper
	GetCurrentCandidatePool(ctx sdk.Context) (hubtypes.CandidatePoolSnapshotState, bool)
	GetCandidatePoolLayout(ctx context.Context, snapshotID []byte) (slotCapacity, segmentBytes, segmentCount uint32, ok bool)
	CandidatePoolSegmentBitmap(ctx context.Context, snapshotID []byte, segmentIndex uint32) ([]byte, error)
	ResolveCandidatePoolMember(ctx context.Context, snapshotID []byte, slot uint32) (hubtypes.CandidatePoolMemberState, hubtypes.CandidateSlotBindingState, error)
	GetCurrentServiceKey(ctx context.Context, participantType, operatorAddress string) (hubtypes.CurrentServiceKeySnapshot, error)
}

// Validate checks everything but effective_day, which the chain sets.
func (e WhitelistEntry) Validate() error {
	if err := validateHash32("model_id", e.ModelId); err != nil {
		return err
	}
	if e.ProfileVersion == 0 {
		return fmt.Errorf("profile_version must be positive")
	}
	if err := validateHash32("standard_spec_hash", e.StandardSpecHash); err != nil {
		return err
	}
	// A zero minimum would leave the model's share of the pool undefined, and a
	// zero reference would truncate every order of a new model to nothing.
	for _, field := range []struct {
		name   string
		amount shared.Amount
	}{{"min_pool_stake", e.MinPoolStake}, {"reference_unit_price", e.ReferenceUnitPrice}} {
		value, err := shared.ParseAmount(field.amount)
		if err != nil {
			return fmt.Errorf("%s: %w", field.name, err)
		}
		if value == 0 {
			return fmt.Errorf("%s must be positive", field.name)
		}
	}
	if e.ReferenceQuantity == 0 {
		return fmt.Errorf("reference_quantity must be positive")
	}
	if e.MinEntities == 0 || e.MinEntities > MaxModelGateMembers {
		return fmt.Errorf("min_entities must be in [1, %d]", MaxModelGateMembers)
	}
	if e.CapMultiplierBps == 0 || e.CapMultiplierBps > maxCapMultiplierBps {
		return fmt.Errorf("cap_multiplier_bps must be in [1, %d]", maxCapMultiplierBps)
	}
	switch e.Status {
	case WhitelistStatus_WHITELIST_STATUS_ACTIVE, WhitelistStatus_WHITELIST_STATUS_DISABLED:
		return nil
	default:
		return fmt.Errorf("status must be ACTIVE or DISABLED")
	}
}

func validateHash32(name string, value []byte) error {
	if len(value) != shared.Hash32KeySize || bytes.Equal(value, make([]byte, shared.Hash32KeySize)) {
		return fmt.Errorf("%s must be %d bytes and not all zero", name, shared.Hash32KeySize)
	}
	return nil
}
