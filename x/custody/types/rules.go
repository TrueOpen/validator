package types

import (
	"fmt"
	"slices"

	shared "github.com/TrueOpen/node/x/shared/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
)

const basisPoints = 10_000

// The accounts of a mainnet with a number of their own. The numbers are part of the
// rules because an account does not say what it is for: whoever writes a mainnet
// genesis has to use them. Every other account falls under the general bounds.
const (
	// LiquidityCustodyID is the account that holds the tokens for the liquidity pool.
	LiquidityCustodyID = uint64(1)
	// ExchangeCustodyID supplies the exchange and alone may have a hot key.
	ExchangeCustodyID = uint64(2)
	// FoundationCustodyID, InvestorCustodyID and TeamCustodyID belong to the
	// foundation, to the investors and to the team.
	FoundationCustodyID = uint64(3)
	InvestorCustodyID   = uint64(4)
	TeamCustodyID       = uint64(5)
)

// ThresholdFloor is the fewest members an account may have and the fewest of them
// that may have to agree.
type ThresholdFloor struct {
	Members   uint32
	Threshold uint32
}

// Rules are the custody rules meant to be set by governance. custody.v1 has no
// parameters yet, so every chain runs PresetRules until it does; the keeper
// reads them in one place.
type Rules struct {
	// TighteningIsImmediate lets a change that only narrows the limits take
	// effect as soon as the threshold approves it.
	TighteningIsImmediate bool
	// TighteningCancelNeedsThreshold keeps one member from stopping such a change.
	TighteningCancelNeedsThreshold bool
	// MainnetFloor bounds an account from below on a chain with real value, except
	// for the accounts in MainnetFloorOf, which have their own bound.
	MainnetFloor   ThresholdFloor
	MainnetFloorOf map[uint64]ThresholdFloor
	// MainnetMinThresholdBps is the least share of the members, rounded up, that has
	// to agree in any account on such a chain.
	MainnetMinThresholdBps uint32
	// MainnetMaxHotDailyLimit is the most, in uto1, the hot key of the exchange's
	// account may take out in a day on such a chain. The members of an account need no
	// daily limit for themselves.
	MainnetMaxHotDailyLimit uint64
}

// PresetRules are preset values. Decided are three of five members for the
// foundation, whose are the liquidity and the exchange account too, and two of three
// for the team and the investors. Whatever has no bound of its own needs what the
// foundation needs. The rest is still to be confirmed.
func PresetRules() Rules {
	twoOfThree := ThresholdFloor{Members: 3, Threshold: 2}
	return Rules{
		TighteningIsImmediate:          true,
		TighteningCancelNeedsThreshold: true,
		MainnetFloor:                   ThresholdFloor{Members: 5, Threshold: 3},
		MainnetFloorOf: map[uint64]ThresholdFloor{
			InvestorCustodyID: twoOfThree, TeamCustodyID: twoOfThree,
		},
		// More than half, so that two of four is not enough either.
		MainnetMinThresholdBps:  5_001,
		MainnetMaxHotDailyLimit: 50_000_000 * 1_000_000,
	}
}

// HasOwnFloor reports whether an account has a bound other than the general one.
func (r Rules) HasOwnFloor(custodyID uint64) bool {
	_, ok := r.MainnetFloorOf[custodyID]
	return ok
}

// ValidateThreshold applies the lower bounds of a mainnet. ValidateMembers has
// the bounds of every chain.
func (r Rules) ValidateThreshold(chainID string, custodyID uint64, members int, threshold uint32) error {
	if !shieldtypes.RequiresMainnetSafeguards(chainID) {
		return nil
	}
	floor, ok := r.MainnetFloorOf[custodyID]
	if !ok {
		floor = r.MainnetFloor
	}
	if uint64(members) < uint64(floor.Members) {
		return fmt.Errorf("an account needs at least %d members on chain %q, got %d", floor.Members, chainID, members)
	}
	share := (uint64(members)*uint64(r.MainnetMinThresholdBps) + basisPoints - 1) / basisPoints
	if least := max(uint64(floor.Threshold), share); uint64(threshold) < least {
		return fmt.Errorf("threshold must be at least %d for %d members on chain %q", least, members, chainID)
	}
	return nil
}

// ValidateHotKey allows a hot key on a mainnet only for the account that supplies the
// exchange, and bounds what a stolen one takes out every day until the members stop it.
func (r Rules) ValidateHotKey(chainID string, custodyID uint64, limits CustodyLimits) error {
	if limits.HotOperatorAddress == "" || !shieldtypes.RequiresMainnetSafeguards(chainID) {
		return nil
	}
	if custodyID != ExchangeCustodyID {
		return fmt.Errorf("custody %d must have no hot operator on chain %q: only custody %d supplies the exchange", custodyID, chainID, ExchangeCustodyID)
	}
	daily, err := shared.ParseAmount(limits.HotDailyLimit)
	if err != nil {
		return fmt.Errorf("hot_daily_limit: %w", err)
	}
	if daily == 0 || daily > r.MainnetMaxHotDailyLimit {
		return fmt.Errorf("hot_daily_limit must be in [1, %d] on chain %q, got %d", r.MainnetMaxHotDailyLimit, chainID, daily)
	}
	return nil
}

// Tightens reports whether next only narrows what can leave the account: no
// larger limit, no new hot destination, and the same hot operator or none. The
// delay and the lifetime must stay, because a longer delay also holds back every
// later correction. Whatever this does not recognise is not a tightening.
func (l CustodyLimits) Tightens(next CustodyLimits) (bool, error) {
	if next.DelaySeconds != l.DelaySeconds || next.ProposalLifetimeSeconds != l.ProposalLifetimeSeconds ||
		next.HotOperatorAddress != "" && next.HotOperatorAddress != l.HotOperatorAddress ||
		next.UnlimitedDaily && !l.UnlimitedDaily {
		return false, nil
	}
	for _, destination := range next.HotDestinationAddresses {
		if !slices.Contains(l.HotDestinationAddresses, destination) {
			return false, nil
		}
	}
	if !l.UnlimitedDaily {
		if ok, err := atMost(next.DailyLimit, l.DailyLimit); err != nil || !ok {
			return false, err
		}
	}
	return atMost(next.HotDailyLimit, l.HotDailyLimit)
}

func atMost(amount, limit shared.Amount) (bool, error) {
	value, err := shared.ParseAmount(amount)
	if err != nil {
		return false, err
	}
	bound, err := shared.ParseAmount(limit)
	return value <= bound, err
}
