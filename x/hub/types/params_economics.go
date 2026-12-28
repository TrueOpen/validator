package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// HubParamsSchemaVersionV4 adds the economics group (HubParamsV2 field 18) to
// the framed parameter body. DefaultHubParams stays below it, and schema_version
// is genesis-only, so a running chain reaches it through an upgrade handler
// (Keeper.MigrateHubEconomics).
const HubParamsSchemaVersionV4 = uint32(4)

// economicsSecondsMaximum bounds every time of the group. Ten years is far above
// any intended value; it keeps a mistyped number from locking bonds or deposits
// for good, and the additions to a block time below from overflowing.
const economicsSecondsMaximum = uint64(10 * 365 * 24 * 60 * 60)

// minServiceUnbondingSeconds is the shortest unbonding time of a GPU node, fourteen
// days. The stakebook has the same limit for the other roles.
const minServiceUnbondingSeconds = uint64(14 * 24 * 60 * 60)

// EconomicsEnabled reports whether the body carries the economics group.
func (p HubParamsV2) EconomicsEnabled() bool {
	return p.SchemaVersion >= HubParamsSchemaVersionV4 && p.Economics != nil
}

// CheckStakelessAdmissionOff refuses admission without a bond where the economic
// model runs or can be turned on. That mode ranks nodes by their own bond alone
// and lets idle ones go, bootstrap funds or not, and it cannot be turned off
// again. A chain with the native token is refused before schema version 4 too:
// otherwise a vote could close its way to the economics group for good.
func (p HubParamsV2) CheckStakelessAdmissionOff() error {
	if !p.DispatchWeight.StakelessAdmission || (p.SchemaVersion < HubParamsSchemaVersionV4 && !p.Phase0.NativeTokenEnabled) {
		return nil
	}
	return fmt.Errorf("dispatch_weight.stakeless_admission is true: it and the economic model exclude each other, so it must be false in the genesis of a native token chain and before the economics upgrade")
}

func validateEconomicsParams(p HubParamsV2) error {
	if err := p.CheckStakelessAdmissionOff(); err != nil {
		return err
	}
	if p.SchemaVersion < HubParamsSchemaVersionV4 {
		if p.Economics != nil {
			return fmt.Errorf("economics requires Hub schema_version %d", HubParamsSchemaVersionV4)
		}
		return nil
	}
	if p.Economics == nil {
		return fmt.Errorf("Hub schema_version %d requires economics", HubParamsSchemaVersionV4)
	}
	e := *p.Economics
	deposit, err := AmountToUint64(e.ModelRegistrationDeposit, true)
	if err != nil {
		return fmt.Errorf("economics.model_registration_deposit: %w", err)
	}
	if _, err := AmountToUint64(e.TreasuryAnnualSpendCap, true); err != nil {
		return fmt.Errorf("economics.treasury_annual_spend_cap: %w", err)
	}
	if _, err := AmountToUint64(e.TreasuryLargeSpendAmount, true); err != nil {
		return fmt.Errorf("economics.treasury_large_spend_amount: %w", err)
	}
	if daily, err := e.refundDailyCap(); err != nil || daily != 0 {
		return fmt.Errorf("economics.overcharge_refund_daily_cap is not supported") // no rule reads it yet
	}
	for _, field := range []struct {
		name  string
		value uint64
	}{
		{"service_unbonding_seconds", e.ServiceUnbondingSeconds},
		{"role_fault_retention_seconds", e.RoleFaultRetentionSeconds},
	} {
		if field.value > economicsSecondsMaximum {
			return fmt.Errorf("economics.%s must be at most %d", field.name, economicsSecondsMaximum)
		}
	}
	if e.ServiceUnbondingSeconds < minServiceUnbondingSeconds {
		return fmt.Errorf("economics.service_unbonding_seconds must be at least %d", minServiceUnbondingSeconds)
	}
	if e.RoleFaultRetentionSeconds < e.ServiceUnbondingSeconds {
		return fmt.Errorf("economics.role_fault_retention_seconds must be at least service_unbonding_seconds")
	}
	// Registering a model costs treasury.model_profile_registration_fee, which is not
	// paid back. The two fields of a refundable deposit are not in use.
	if deposit != 0 || e.ModelDepositHoldSeconds != 0 {
		return fmt.Errorf("economics.model_registration_deposit and model_deposit_hold_seconds must be zero")
	}
	return nil
}

// economicsCanonicalValues frames field 18. Below schema version 4 the body has
// no such field, so earlier commitments stay as they were.
func economicsCanonicalValues(p HubParamsV2) []canonicalHubParamsValue {
	if !p.EconomicsEnabled() {
		return nil
	}
	e := *p.Economics
	fields := []canonicalHubParamsValue{
		hubParamsScalar(shared.Uint64BE(e.ServiceUnbondingSeconds)),
		hubParamsAmount(e.ModelRegistrationDeposit),
		hubParamsAmount(e.TreasuryAnnualSpendCap),
		hubParamsAmount(e.TreasuryLargeSpendAmount),
		hubParamsScalar(shared.Uint64BE(e.RoleFaultRetentionSeconds)),
		hubParamsScalar(shared.Uint64BE(e.ModelDepositHoldSeconds)),
	}
	// Field 7 is framed only when set: a body recorded before it existed keeps its
	// hash.
	if daily, err := e.refundDailyCap(); err != nil || daily != 0 {
		fields = append(fields, hubParamsAmount(*e.OverchargeRefundDailyCap))
	}
	return []canonicalHubParamsValue{hubParamsMessage(fields...)}
}

func (e EconomicsParamsV1) refundDailyCap() (uint64, error) {
	if e.OverchargeRefundDailyCap == nil {
		return 0, nil
	}
	return shared.ParseAmount(*e.OverchargeRefundDailyCap)
}

// OptionalAmount parses an amount added by a later schema: rows written before
// it hold the empty string, which counts as zero.
func OptionalAmount(amount shared.Amount) (uint64, error) {
	if amount.AtomicUnits == "" {
		return 0, nil
	}
	return shared.ParseAmount(amount)
}

const (
	SecondsPerDay = uint64(24 * 60 * 60)
	// TreasurySpendYearDays is a chain constant: a spend year is 365 UTC days
	// counted from the genesis day.
	TreasurySpendYearDays     = uint64(365)
	MaxTreasurySpendMemoBytes = 256
)

// IsTreasuryPurposeCode reports whether the code is in the closed set.
func IsTreasuryPurposeCode(code TreasuryPurposeCode) bool {
	switch code {
	case TreasuryPurposeCode_TREASURY_PURPOSE_CODE_INFRASTRUCTURE,
		TreasuryPurposeCode_TREASURY_PURPOSE_CODE_SECURITY_RESPONSE,
		TreasuryPurposeCode_TREASURY_PURPOSE_CODE_GOVERNANCE_OPERATION:
		return true
	}
	return false
}
