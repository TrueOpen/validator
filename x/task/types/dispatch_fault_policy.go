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
	// OrderMultipleBps is the penalty of an order-sized fault as a multiple of the order value;
	// 10,000 is once the order value.
	OrderMultipleBps uint32
	// OrderCapMultipleBps bounds what one order costs a gateway, also as a multiple of the order
	// value: every penalty of the order and what its omitted members were compensated. See OrderCap.
	OrderCapMultipleBps uint32
	// AccountDailyCapBps bounds the penalties a gateway's compensation account pays in one day, as a
	// share of its balance when the day began. 0 is no bound. Compensation is not bounded: it is
	// owed to the member that was left out.
	AccountDailyCapBps uint32
	// StakeDailyCapBps bounds what a gateway's stake pays in one day for order-sized penalties the
	// account did not cover, as a share of the stake when the day began.
	StakeDailyCapBps uint32
	// SuspendRatioBps, SuspendMinFaults and SuspendMinBuyers suspend a gateway when all three are
	// reached for the records of one day: the ratio alone would hit a gateway with few orders, the
	// count alone one with many, and without the last one buyer could bring it about.
	SuspendRatioBps  uint32
	SuspendMinFaults uint64
	SuspendMinBuyers uint64
}

const (
	bpsOne = uint64(10_000)

	// MaxDispatchOrderMultipleBps is 100 times the order value.
	MaxDispatchOrderMultipleBps = uint32(1_000_000)

	// RecommendedDispatchOrderMultipleBps is 3 times the order value, for a trial. The multiple has
	// to exceed what a fault gains, in order values, divided by how often it is found; it is raised
	// once both are measured and the ways an honest gateway can be faulted are closed.
	RecommendedDispatchOrderMultipleBps = uint32(30_000)
	// RecommendedDispatchOrderCapMultipleBps is one fault: a single error of a gateway often shows
	// in several rounds of an order.
	RecommendedDispatchOrderCapMultipleBps = RecommendedDispatchOrderMultipleBps
	// RecommendedDispatchAccountDailyCapBps is a fifth of the account a day, which leaves the
	// operator of a gateway with a software error days to react.
	RecommendedDispatchAccountDailyCapBps = uint32(2_000)
	// RecommendedDispatchStakeDailyCapBps is 1% of the stake a day, for the same reason.
	RecommendedDispatchStakeDailyCapBps = uint32(100)
	// RecommendedDispatchSuspendRatioBps is 5% of the records of the day.
	RecommendedDispatchSuspendRatioBps = uint32(500)
	// RecommendedDispatchSuspendMinFaults keeps a gateway with a handful of records out of reach.
	RecommendedDispatchSuspendMinFaults = uint64(20)
	// RecommendedDispatchSuspendMinBuyers is how many buyers the faulty orders must be from.
	RecommendedDispatchSuspendMinBuyers = uint64(5)
)

// RecommendedDispatchFaultPolicy is a conservative starting point for governance. It is not a
// default: nothing applies it by itself.
func RecommendedDispatchFaultPolicy() DispatchFaultPolicy {
	return DispatchFaultPolicy{
		OrderMultipleBps: RecommendedDispatchOrderMultipleBps, OrderCapMultipleBps: RecommendedDispatchOrderCapMultipleBps,
		AccountDailyCapBps: RecommendedDispatchAccountDailyCapBps, StakeDailyCapBps: RecommendedDispatchStakeDailyCapBps,
		SuspendRatioBps: RecommendedDispatchSuspendRatioBps, SuspendMinFaults: RecommendedDispatchSuspendMinFaults, SuspendMinBuyers: RecommendedDispatchSuspendMinBuyers,
	}
}

func (p DispatchFaultPolicy) Validate() error {
	switch {
	case p.OrderMultipleBps > MaxDispatchOrderMultipleBps || p.OrderCapMultipleBps > MaxDispatchOrderMultipleBps:
		return fmt.Errorf("dispatch fault multiple exceeds %d bps", MaxDispatchOrderMultipleBps)
	case p.OrderCapMultipleBps < p.OrderMultipleBps:
		return fmt.Errorf("the cap of an order must cover one fault")
	case p.OrderMultipleBps == 0 && (p.OrderCapMultipleBps != 0 || p.AccountDailyCapBps != 0 || p.StakeDailyCapBps != 0):
		return fmt.Errorf("the caps have no effect without an order multiple")
	case uint64(p.AccountDailyCapBps) > bpsOne || uint64(p.StakeDailyCapBps) > bpsOne || uint64(p.SuspendRatioBps) > bpsOne:
		return fmt.Errorf("dispatch fault shares must be at most %d bps", bpsOne)
	case (p.SuspendRatioBps == 0) != (p.SuspendMinFaults == 0) || (p.SuspendRatioBps == 0) != (p.SuspendMinBuyers == 0):
		return fmt.Errorf("suspension needs a ratio, a minimum count and a minimum of buyers")
	}
	return nil
}

// ForFeeRule is the policy an order of this fee rule is under. Before rule 5 the chain also faults a
// gateway for not promoting the session's last Worker, which an honest one can do, so those rules
// keep the fixed amounts whatever the parameters say.
func (p DispatchFaultPolicy) ForFeeRule(rule uint64) DispatchFaultPolicy {
	if rule < TaskFeeRuleVersionV5 {
		return DispatchFaultPolicy{}
	}
	return p
}

// OrderSizedDispatchFault reports whether a fault of this kind costs a multiple of the order value.
// It does when the chain proves it from what was fixed at dispatch: the draw, and two acceptances
// signed for one order.
//
// The other kinds keep the fixed amount, take nothing from the stake and never count to suspension.
// SKIP and ROSTER_UNAVAILABLE are upheld when a gateway does not answer in time, which an honest one
// that is offline does for many orders at once. OMISSION is judged under stakeless admission by the
// member's bond, load and quota when the challenge is handled, not when the order was dispatched,
// so an honest gateway can lose one.
func OrderSizedDispatchFault(kind shared.DispatchChallengeKindV1) bool {
	return kind == shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_DRAW ||
		kind == shared.DispatchChallengeKindV1_DISPATCH_CHALLENGE_KIND_V1_DOUBLE_DISPATCH
}

// OrderCap is the most one order costs a gateway: the multiple of its value, or the largest fixed
// amount if that is more, so that an order of little value still costs a fault. Only compensation
// can go past it, because it is paid in full whatever the cap.
func (p DispatchFaultPolicy) OrderCap(orderValue, largestFixed uint64) uint64 {
	return max(saturatingBps(orderValue, p.OrderCapMultipleBps), largestFixed)
}

// Penalty is what an upheld challenge of this kind costs beside its compensation. fixed is the
// amount of its kind, largestFixed the largest amount of any kind. charged is what the order cost
// before, by the Task and not by the record, since DOUBLE_DISPATCH may have no record: penalties at
// their nominal amount, collected or not, and compensation. Without a multiple the penalty is the
// fixed amount, as before this policy.
func (p DispatchFaultPolicy) Penalty(kind shared.DispatchChallengeKindV1, fixed, largestFixed, orderValue, charged, compensation uint64) uint64 {
	if p.OrderMultipleBps == 0 {
		return fixed
	}
	penalty := fixed
	if OrderSizedDispatchFault(kind) {
		penalty = max(fixed, saturatingBps(orderValue, p.OrderMultipleBps))
	}
	room := p.OrderCap(orderValue, largestFixed)
	room -= min(room, charged)
	room -= min(room, compensation)
	return min(penalty, room)
}

// DispatchPurse is what a gateway's compensation account or stake holds now, held when the day
// began, and has paid in penalties since. The start of the day fixes the daily bound, so that it
// does not move with what is taken.
type DispatchPurse struct {
	Balance, DayStart, TakenToday uint64
}

func (s DispatchPurse) room(capBps uint32) uint64 {
	limit := saturatingBps(s.DayStart, capBps)
	return min(s.Balance, limit-min(limit, s.TakenToday))
}

// DispatchCollection says where a penalty comes from. Owed is collected on later days, by the same
// rule, and a gateway that owes takes no new order: otherwise a fault would cost nothing once the
// bounds of the day are reached.
type DispatchCollection struct {
	FromAccount, FromStake, Owed uint64
}

// Collect divides a penalty, or an amount owed from an earlier day, over the account, the stake and
// the debt. The account is as it stands after compensation was paid. Of a fault that is not
// order-sized, what the account does not cover is dropped, as it is today.
func (p DispatchFaultPolicy) Collect(kind shared.DispatchChallengeKindV1, penalty uint64, account, stake DispatchPurse) DispatchCollection {
	fromAccount := account.Balance
	if p.AccountDailyCapBps != 0 {
		fromAccount = account.room(p.AccountDailyCapBps)
	}
	out := DispatchCollection{FromAccount: min(penalty, fromAccount)}
	if p.OrderMultipleBps == 0 || !OrderSizedDispatchFault(kind) {
		return out
	}
	rest := penalty - out.FromAccount
	out.FromStake = min(rest, stake.room(p.StakeDailyCapBps))
	out.Owed = rest - out.FromStake
	return out
}

// DispatchDay counts a gateway's records of one day. A fault counts on the day its order was
// recorded, not on the day the challenge was upheld, or the share would mix two days.
type DispatchDay struct {
	Records uint64
	// FaultyOrders are the orders with an order-sized fault, each counted once; FaultyBuyers are the
	// buyers they are from.
	FaultyOrders, FaultyBuyers uint64
}

// Suspends reports whether the faults of one day suspend a gateway.
func (p DispatchFaultPolicy) Suspends(day DispatchDay) bool {
	if p.SuspendMinFaults == 0 || p.SuspendRatioBps == 0 || day.FaultyOrders < p.SuspendMinFaults || day.FaultyBuyers < p.SuspendMinBuyers {
		return false
	}
	leftHi, leftLo := bits.Mul64(day.FaultyOrders, bpsOne)
	rightHi, rightLo := bits.Mul64(day.Records, uint64(p.SuspendRatioBps))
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
