package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// maxWaivedBond is a thousand million units of the business denom. It keeps the sum
// with a real bond far from an overflow.
const maxWaivedBond = uint64(1_000_000_000_000_000)

// WaivedBondUnits is the bond every registered GPU node is credited with. Nobody owns
// it, so no slash base and no seat on a verification panel may count it.
func (p HubParamsV2) WaivedBondUnits() uint64 {
	if p.NoBond == nil || !p.EconomicsEnabled() {
		return 0
	}
	// Validate has parsed the amount.
	amount, _ := shared.ParseAmount(p.NoBond.WaivedBond)
	return amount
}

func validateNoBondParams(p HubParamsV2) error {
	if p.NoBond == nil {
		return nil
	}
	n := *p.NoBond
	if !p.EconomicsEnabled() {
		return fmt.Errorf("no_bond requires Hub schema_version %d", HubParamsSchemaVersionV4)
	}
	if p.DispatchWeight.StakelessAdmission {
		return fmt.Errorf("no_bond and dispatch_weight.stakeless_admission exclude each other")
	}
	waived, err := AmountToUint64(n.WaivedBond, true)
	if err != nil {
		return fmt.Errorf("no_bond.waived_bond: %w", err)
	}
	if n.AdmissionCheckRule != 0 || n.AdmissionCheckDeadlineBlocks != 0 || n.AdmissionCheckRetryBlocks != 0 {
		return fmt.Errorf("no_bond.admission_check_rule is not supported by this version")
	}
	if waived == 0 {
		return fmt.Errorf("no_bond must be left out when every field of it is zero")
	}
	if waived > maxWaivedBond {
		return fmt.Errorf("no_bond.waived_bond must be at most %d", maxWaivedBond)
	}
	// Below any of these a node could register and then never get an order.
	initial, err := shared.ParseAmount(p.Service.ServiceBondMinInitial)
	if err != nil {
		return fmt.Errorf("service_bond_min_initial: %w", err)
	}
	if waived < initial {
		return fmt.Errorf("no_bond.waived_bond must be at least service_bond_min_initial %d", initial)
	}
	for _, tier := range p.Service.WorkerBondFloorByTier {
		floor, err := shared.ParseAmount(tier.MinBond)
		if err != nil {
			return fmt.Errorf("worker_bond_floor_by_tier: %w", err)
		}
		if waived < floor {
			return fmt.Errorf("no_bond.waived_bond must be at least the floor %d of tier %d", floor, tier.ResourceTier)
		}
	}
	return nil
}

// noBondCanonicalValues frames field 21, after every other field and only when it is
// set: a body without it keeps its hash.
func noBondCanonicalValues(p HubParamsV2) []canonicalHubParamsValue {
	if p.NoBond == nil {
		return nil
	}
	n := *p.NoBond
	return []canonicalHubParamsValue{hubParamsMessage(
		hubParamsAmount(n.WaivedBond),
		hubParamsScalar(shared.Uint32BE(n.AdmissionCheckRule)),
		hubParamsScalar(shared.Uint64BE(n.AdmissionCheckDeadlineBlocks)),
		hubParamsScalar(shared.Uint64BE(n.AdmissionCheckRetryBlocks)),
	)}
}

// noBondGenesisOnlyChanged names the field that only a genesis or an upgrade handler
// may change. The stored support of every model counts the waived bond, and a check
// that starts at once would leave every Worker in service without orders.
func noBondGenesisOnlyChanged(current, next HubParamsV2) (GenesisOnlyHubParamsField, bool) {
	if current.WaivedBondUnits() != next.WaivedBondUnits() {
		return GenesisOnlyHubParamsField{Name: "no_bond.waived_bond", RequiresSupportReindex: true}, true
	}
	if current.NoBond.GetAdmissionCheckRule() != next.NoBond.GetAdmissionCheckRule() {
		return GenesisOnlyHubParamsField{Name: "no_bond.admission_check_rule"}, true
	}
	return GenesisOnlyHubParamsField{}, false
}
