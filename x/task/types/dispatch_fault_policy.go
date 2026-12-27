package types

import (
	"fmt"
	"math/bits"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// DispatchFaultPolicy sizes the penalty of an upheld dispatch challenge by the order it concerns.
// It will be read from the Task's frozen DispatchParamsV1 once that message has these fields; the
// zero value is today's rule, the fixed amount per kind. The amounts are not final.
type DispatchFaultPolicy struct {
	// OrderMultipleBps is the penalty of a proven fault as a multiple of the order value; 10,000 is
	// once the order value.
	OrderMultipleBps uint32
	// OrderCapMultipleBps bounds what all faults of one order cost together, also as a multiple of
	// the order value. The bound is never below the fixed amounts, see OrderCap.
	OrderCapMultipleBps uint32
	// StakeDailyCapBps bounds what a gateway's stake pays in one day for penalties its compensation
	// account could not cover.
	StakeDailyCapBps uint32
	// SuspendRatioBps and SuspendMinFaults suspend a gateway when both are reached in one day: the
	// ratio alone would hit a gateway with few orders, the count alone one with many.
	SuspendRatioBps  uint32
	SuspendMinFaults uint64
}

const (
	bpsOne = uint64(10_000)

	// MaxDispatchOrderMultipleBps is 100 times the order value.
	MaxDispatchOrderMultipleBps = uint32(1_000_000)

	// RecommendedDispatchOrderMultipleBps is 10 times the order value. A fault does not pay when
	// multiple * P(detected) > gain / order value. The gain is taken as at most the order value, and
	// P(detected) as at least 10%: one watching node reads every record, so the real figure is far
	// higher whenever any node watches.
	RecommendedDispatchOrderMultipleBps = uint32(100_000)
	// RecommendedDispatchOrderCapMultipleBps leaves room for two proven faults of one order.
	RecommendedDispatchOrderCapMultipleBps = 2 * RecommendedDispatchOrderMultipleBps
	// RecommendedDispatchStakeDailyCapBps is 1% of the stake a day, so that a software error costs a
	// gateway little before its operator can react.
	RecommendedDispatchStakeDailyCapBps = uint32(100)
	// RecommendedDispatchSuspendRatioBps is 5% of the records of the day.
	RecommendedDispatchSuspendRatioBps = uint32(500)
	// RecommendedDispatchSuspendMinFaults keeps a gateway with a handful of records out of reach.
	RecommendedDispatchSuspendMinFaults = uint64(20)
)

// RecommendedDispatchFaultPolicy is a conservative starting point for governance. It is not a
// default: nothing applies it by itself.
func RecommendedDispatchFaultPolicy() DispatchFaultPolicy {
	return DispatchFaultPolicy{
		OrderMultipleBps: RecommendedDispatchOrderMultipleBps, OrderCapMultipleBps: RecommendedDispatchOrderCapMultipleBps,
		StakeDailyCapBps: RecommendedDispatchStakeDailyCapBps,
		SuspendRatioBps:  RecommendedDispatchSuspendRatioBps, SuspendMinFaults: RecommendedDispatchSuspendMinFaults,
	}
}

func (p DispatchFaultPolicy) Validate() error {
	switch {
	case p.OrderMultipleBps > MaxDispatchOrderMultipleBps || p.OrderCapMultipleBps > MaxDispatchOrderMultipleBps:
		return fmt.Errorf("dispatch fault multiple exceeds %d bps", MaxDispatchOrderMultipleBps)
	case p.OrderCapMultipleBps < p.OrderMultipleBps:
		return fmt.Errorf("the cap of an order must cover one fault")
	case uint64(p.StakeDailyCapBps) > bpsOne || uint64(p.SuspendRatioBps) > bpsOne:
		return fmt.Errorf("dispatch fault shares must be at most %d bps", bpsOne)
	case (p.SuspendRatioBps == 0) != (p.SuspendMinFaults == 0):
		return fmt.Errorf("suspension needs both a ratio and a minimum count")
	}
	return nil
}

// ProvenDispatchFault reports whether the chain itself proves a fault of this kind. SKIP and
// ROSTER_UNAVAILABLE are upheld when a gateway does not answer in time, which an honest gateway that
// is offline does for many orders at once: they keep the fixed amount and never count to suspension.
func ProvenDispatchFault(kind shared.DispatchChallengeKindV1) bool {
	switch kind {
	case shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_OMISSION,
		shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_DRAW,
		shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_DOUBLE_DISPATCH:
		return true
	default:
		return false
	}
}

// OrderCap is the most all faults of an order cost together: the multiple of its value, or the
// largest fixed amount if that is more, so that an order of little value still costs a fault.
func (p DispatchFaultPolicy) OrderCap(orderValue, largestFixed uint64) uint64 {
	return max(saturatingBps(orderValue, p.OrderCapMultipleBps), largestFixed)
}

// Penalty is what an upheld challenge of this kind costs. fixed is the amount of its kind, charged
// what earlier faults of the same order cost already, largestFixed the largest amount of any kind.
// Without a multiple it is the fixed amount, as before this policy.
func (p DispatchFaultPolicy) Penalty(kind shared.DispatchChallengeKindV1, fixed, largestFixed, orderValue, charged uint64) uint64 {
	if p.OrderMultipleBps == 0 {
		return fixed
	}
	penalty := fixed
	if ProvenDispatchFault(kind) {
		penalty = max(fixed, saturatingBps(orderValue, p.OrderMultipleBps))
	}
	limit := p.OrderCap(orderValue, largestFixed)
	return min(penalty, limit-min(limit, charged))
}

// StakeShortfall is what the stake pays of a penalty the compensation account covered only in part.
// stakeAtDayStart fixes the daily bound, so that it does not move with what is taken that day.
func (p DispatchFaultPolicy) StakeShortfall(kind shared.DispatchChallengeKindV1, penalty, paid, stakeAtDayStart, takenToday uint64) uint64 {
	if !ProvenDispatchFault(kind) || paid >= penalty {
		return 0
	}
	limit := saturatingBps(stakeAtDayStart, p.StakeDailyCapBps)
	return min(penalty-paid, limit-min(limit, takenToday))
}

// Suspends reports whether the proven faults among a gateway's records of one day suspend it.
// faultyOrders counts orders, not challenges: one order can have several.
func (p DispatchFaultPolicy) Suspends(faultyOrders, records uint64) bool {
	if p.SuspendMinFaults == 0 || p.SuspendRatioBps == 0 || faultyOrders < p.SuspendMinFaults {
		return false
	}
	leftHi, leftLo := bits.Mul64(faultyOrders, bpsOne)
	rightHi, rightLo := bits.Mul64(records, uint64(p.SuspendRatioBps))
	return leftHi > rightHi || leftHi == rightHi && leftLo >= rightLo
}

// saturatingBps is floor(amount * bps / 10,000), or the largest uint64 when that does not fit.
func saturatingBps(amount uint64, bps uint32) uint64 {
	hi, lo := bits.Mul64(amount, uint64(bps))
	if hi >= bpsOne {
		return ^uint64(0)
	}
	quotient, _ := bits.Div64(hi, lo, bpsOne)
	return quotient
}
