package types

import (
	"fmt"
	"math"
	"slices"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// This file holds the arithmetic of WorkerLimitHistoryState: the lowest bond in
// force and the lowest order quota left of a Worker over the latest blocks, and
// its dispatch pauses. A dispatch record reaches the chain some blocks after the
// gateway looked at a Worker, and by then the values may have changed.
const (
	// WorkerLimitRangeBlocks is the length of the height ranges that share one
	// lowest value.
	WorkerLimitRangeBlocks = uint64(100)
	// WorkerLimitRanges is the number of ranges kept. A record is accepted for at
	// most dispatch.ProtocolRotationWindowHardLimitsV1().RecordDeadlineBlocks (600)
	// blocks, which touch seven ranges.
	WorkerLimitRanges = uint64(8)
	// MaxWorkerLimitPauses bounds the pauses of one row. The two earliest are
	// joined when there are more, which only makes a pause look longer.
	MaxWorkerLimitPauses = 8
	// MaxWorkerLimitTerms bounds the parameter changes kept at a time. A change
	// beyond it is refused until the earlier ones are out of the window.
	MaxWorkerLimitTerms = 16
	// WorkerQuotaUnlimited stands for an order quota that was not set.
	WorkerQuotaUnlimited = uint64(math.MaxUint64)
)

// WorkerLimitWindowStart is the first height a history brought up to date at height
// covers.
func WorkerLimitWindowStart(height uint64) uint64 {
	current := height / WorkerLimitRangeBlocks
	return (current - min(current, WorkerLimitRanges-1)) * WorkerLimitRangeBlocks
}

// SettlementPeriodStart says which settlement period runs from Height on.
type SettlementPeriodStart struct {
	Height uint64
	Period uint64
	// Unset is true when no period, and so no order quota, was set.
	Unset bool
	// Changed marks a start that a parameter update caused within the block. The
	// period before it still counted in the earlier part of that block.
	Changed bool
}

// WorkerLimitSource is what the limits of one Worker are computed from. Nothing in
// it changes between two writes to the Worker, except by height.
type WorkerLimitSource struct {
	// Bond is the stored row, the zero value for an operator without one.
	Bond ServiceBondState
	// Bootstrap is the usable part of the bootstrap funds.
	Bootstrap uint64
	// Terms ascend by height and start at or below the first height asked for.
	Terms []WorkerLimitTermsState
	// Periods ascend by height and start at or below the first height asked for.
	Periods []SettlementPeriodStart
	// Used returns the reserved and settled order value of a period.
	Used func(period uint64) (uint64, error)
}

// NewWorkerLimitTerms takes the limits out of the Hub parameters.
func NewWorkerLimitTerms(params HubParamsV2, height uint64) WorkerLimitTermsState {
	return WorkerLimitTermsState{
		Height:                          height,
		WorkerQuotaPeriodValueBpsOfBond: params.Service.WorkerQuotaPeriodValueBpsOfBond,
		WorkerBondOrderValueMultiple:    params.Service.WorkerBondOrderValueMultiple,
		WorkerBondFloorByTier:           slices.Clone(params.Service.WorkerBondFloorByTier),
		EpochLengthBlocks:               params.Epoch.EpochLengthBlocks,
	}
}

// SameLimits compares two rows without their heights.
func (t WorkerLimitTermsState) SameLimits(other WorkerLimitTermsState) bool {
	return t.WorkerQuotaPeriodValueBpsOfBond == other.WorkerQuotaPeriodValueBpsOfBond &&
		t.WorkerBondOrderValueMultiple == other.WorkerBondOrderValueMultiple &&
		t.EpochLengthBlocks == other.EpochLengthBlocks &&
		slices.EqualFunc(t.WorkerBondFloorByTier, other.WorkerBondFloorByTier, func(a, b WorkerBondFloorV1) bool { return a.Equal(b) })
}

// inForceAt returns the rows that counted at height: the last one at or below it
// and, in the block of a change, everything it replaced there.
func inForceAt[T any](rows []T, height uint64, start func(T) (height uint64, midBlock bool)) []T {
	last := -1
	for i, row := range rows {
		if at, _ := start(row); at > height {
			break
		}
		last = i
	}
	if last < 0 {
		return nil
	}
	first := last
	for first > 0 {
		if at, midBlock := start(rows[first]); at != height || !midBlock {
			break
		}
		first--
	}
	return rows[first : last+1]
}

func (s WorkerLimitSource) termsAt(height uint64) []WorkerLimitTermsState {
	return inForceAt(s.Terms, height, func(t WorkerLimitTermsState) (uint64, bool) { return t.Height, true })
}

func (s WorkerLimitSource) periodsAt(height uint64) []SettlementPeriodStart {
	return inForceAt(s.Periods, height, func(p SettlementPeriodStart) (uint64, bool) { return p.Height, p.Changed })
}

func (s WorkerLimitSource) bondAt(height uint64, terms WorkerLimitTermsState) uint64 {
	if !IsCandidateEligibleBondStatus(s.Bond.Status) && s.Bond.Status != ServiceBondStatusUnbonding {
		return 0
	}
	bond, overflow := shared.CheckedAddUint64(EffectiveActiveBond(s.Bond, shared.EpochForHeight(height, terms.EpochLengthBlocks)), s.Bootstrap)
	if overflow {
		return math.MaxUint64
	}
	return bond
}

func (s WorkerLimitSource) quotaLeft(bond uint64, terms WorkerLimitTermsState, period SettlementPeriodStart) (uint64, error) {
	if terms.WorkerQuotaPeriodValueBpsOfBond == 0 || period.Unset {
		return WorkerQuotaUnlimited, nil
	}
	used, err := s.Used(period.Period)
	if err != nil {
		return 0, err
	}
	return WorkerQuotaRemaining(WorkerPeriodQuota(bond, terms.WorkerQuotaPeriodValueBpsOfBond), used, 0), nil
}

// turningPoints lists, in ascending order, the heights of [from, to] at which a
// limit can differ from the block before, from itself included.
func (s WorkerLimitSource) turningPoints(from, to uint64) []uint64 {
	points := []uint64{from}
	add := func(height uint64) {
		if height > from && height <= to {
			points = append(points, height)
		}
	}
	for start := WorkerLimitWindowStart(to); start <= to; start += WorkerLimitRangeBlocks {
		add(start)
	}
	for _, terms := range s.Terms {
		add(terms.Height)
		// A deposit comes into force with the first block of its epoch.
		if start, _, err := shared.EpochHeightRange(s.Bond.EffectiveBondEpoch, terms.EpochLengthBlocks); err == nil {
			add(start)
		}
	}
	for _, period := range s.Periods {
		add(period.Height)
	}
	slices.Sort(points)
	return slices.Compact(points)
}

func (r *WorkerLimitHistoryState) lower(height, bond, quotaLeft uint64) {
	start := height - height%WorkerLimitRangeBlocks
	if len(r.Lows) == 0 || r.Lows[len(r.Lows)-1].StartHeight != start {
		r.Lows = append(r.Lows, WorkerLimitLowState{StartHeight: start, MinBond: bond, MinQuotaLeft: quotaLeft})
		return
	}
	last := &r.Lows[len(r.Lows)-1]
	last.MinBond, last.MinQuotaLeft = min(last.MinBond, bond), min(last.MinQuotaLeft, quotaLeft)
}

// NewWorkerLimitHistory starts the row of an operator that was not written to since
// the history began, so that whatever its bond row says held all along.
func NewWorkerLimitHistory(operator string, since, height uint64, bond ServiceBondState) WorkerLimitHistoryState {
	first := max(since, WorkerLimitWindowStart(height))
	row := WorkerLimitHistoryState{OperatorAddress: operator, SinceHeight: since, UpdatedHeight: first - min(first, 1)}
	if bond.DispatchPaused {
		row.Pauses = []DispatchPauseSpanState{{StartHeight: first}}
	}
	return row
}

// Advance brings the row up to height, before source changes. source is what held
// since the last update.
func (r *WorkerLimitHistoryState) Advance(source WorkerLimitSource, height uint64) error {
	window := WorkerLimitWindowStart(height)
	r.Lows = slices.DeleteFunc(r.Lows, func(low WorkerLimitLowState) bool { return low.StartHeight < window })
	r.Pauses = slices.DeleteFunc(r.Pauses, func(pause DispatchPauseSpanState) bool { return pause.EndHeight != 0 && pause.EndHeight < window })
	if from := max(r.UpdatedHeight+1, r.SinceHeight, window); from <= height {
		for _, point := range source.turningPoints(from, height) {
			if err := r.observe(source, point); err != nil {
				return err
			}
		}
	}
	r.UpdatedHeight = max(r.UpdatedHeight, height)
	return nil
}

func (r *WorkerLimitHistoryState) observe(source WorkerLimitSource, height uint64) error {
	allTerms, periods := source.termsAt(height), source.periodsAt(height)
	if len(allTerms) == 0 || len(periods) == 0 {
		return fmt.Errorf("the limits in force at height %d are not known", height)
	}
	for _, terms := range allTerms {
		bond := source.bondAt(height, terms)
		for _, period := range periods {
			left, err := source.quotaLeft(bond, terms, period)
			if err != nil {
				return err
			}
			r.lower(height, bond, left)
		}
	}
	return nil
}

// Observe records what holds after a write at height, to which the row was advanced
// before.
func (r *WorkerLimitHistoryState) Observe(source WorkerLimitSource, height uint64) error {
	if err := r.observe(source, height); err != nil {
		return err
	}
	r.BootstrapValue = source.Bootstrap
	r.setPaused(source.Bond.DispatchPaused, height)
	return nil
}

func (r *WorkerLimitHistoryState) setPaused(paused bool, height uint64) {
	last := len(r.Pauses) - 1
	open := last >= 0 && r.Pauses[last].EndHeight == 0
	switch {
	case paused == open:
	case !paused:
		r.Pauses[last].EndHeight = height
	case last >= 0 && r.Pauses[last].EndHeight == height:
		r.Pauses[last].EndHeight = 0
	default:
		r.Pauses = append(r.Pauses, DispatchPauseSpanState{StartHeight: height})
		if len(r.Pauses) > MaxWorkerLimitPauses {
			r.Pauses[1].StartHeight = r.Pauses[0].StartHeight
			r.Pauses = slices.Delete(r.Pauses, 0, 1)
		}
	}
}

// WorkerLimits is the tightest a Worker was limited over some heights.
type WorkerLimits struct {
	MinBond      uint64
	MinQuotaLeft uint64
	Paused       bool
	// Terms are the parameter rows that were in force.
	Terms []WorkerLimitTermsState
}

// Between reads an advanced row over [from, to], rounded out to whole ranges.
func (r WorkerLimitHistoryState) Between(from, to uint64) WorkerLimits {
	limits := WorkerLimits{MinBond: math.MaxUint64, MinQuotaLeft: WorkerQuotaUnlimited}
	for _, low := range r.Lows {
		if low.StartHeight <= to && low.StartHeight+WorkerLimitRangeBlocks > from {
			limits.MinBond, limits.MinQuotaLeft = min(limits.MinBond, low.MinBond), min(limits.MinQuotaLeft, low.MinQuotaLeft)
		}
	}
	for _, pause := range r.Pauses {
		if pause.StartHeight <= to && (pause.EndHeight == 0 || pause.EndHeight >= from) {
			limits.Paused = true
		}
	}
	// The row goes with the node, and its pauses with the row. A node without a bond
	// took no orders either way.
	limits.Paused = limits.Paused || limits.MinBond == 0
	return limits
}

// KeepLimitTerms drops the rows that no height from window on needs: all but the
// last of those at or below it.
func KeepLimitTerms[T any](rows []T, window uint64, height func(T) uint64) []T {
	first := 0
	for i, row := range rows {
		if height(row) < window {
			first = i
		}
	}
	return rows[first:]
}

// LimitTermsBetween returns the rows that were in force somewhere in [from, to].
func LimitTermsBetween[T any](rows []T, from, to uint64, height func(T) uint64) []T {
	rows = KeepLimitTerms(rows, from, height)
	for i, row := range rows {
		if height(row) > to {
			return rows[:i]
		}
	}
	return rows
}

// AppendLimitTerms adds next to rows after the values changed. When it refuses, a Hub
// parameter update that sets worker_limit_history_start_height to 0 lifts the bound,
// in the same update for Hub parameters and before the update for Task parameters. An empty history
// starts with the values replaced, which held since the history began.
func AppendLimitTerms[T any](rows []T, since, height uint64, current, next T, at func(T) uint64) ([]T, error) {
	rows = slices.DeleteFunc(slices.Clone(rows), func(row T) bool { return at(row) < since })
	if len(rows) == 0 {
		rows = append(rows, current)
	}
	rows = append(KeepLimitTerms(rows, WorkerLimitWindowStart(height), at), next)
	if len(rows) > MaxWorkerLimitTerms {
		return nil, fmt.Errorf("the order limits already changed %d times in the last %d blocks", MaxWorkerLimitTerms-1, WorkerLimitRanges*WorkerLimitRangeBlocks)
	}
	return rows, nil
}

func validateWorkerLimitParams(p HubParamsV2) error {
	if p.WorkerLimitHistoryStartHeight == 0 {
		return nil
	}
	if p.SchemaVersion < HubParamsSchemaVersionV4 {
		return fmt.Errorf("worker_limit_history_start_height requires Hub schema_version %d", HubParamsSchemaVersionV4)
	}
	if p.DispatchWeight.StakelessAdmission {
		return fmt.Errorf("worker_limit_history_start_height requires admission by bond")
	}
	return nil
}

// ValidateWorkerLimitTransition lets the history begin only at a height still to
// come: every change from that height on is then recorded.
func ValidateWorkerLimitTransition(current, next HubParamsV2, height uint64) error {
	start := next.WorkerLimitHistoryStartHeight
	if start == 0 || start == current.WorkerLimitHistoryStartHeight || start > height {
		return nil
	}
	return fmt.Errorf("worker_limit_history_start_height %d must be above the current height %d", start, height)
}

// workerLimitCanonicalValues frames field 20 only when it is set, together with its
// number: two optional fields that hold the same value must not encode alike.
func workerLimitCanonicalValues(p HubParamsV2) []canonicalHubParamsValue {
	if p.WorkerLimitHistoryStartHeight == 0 {
		return nil
	}
	return []canonicalHubParamsValue{hubParamsMessage(hubParamsScalar(shared.Uint32BE(20)), hubParamsScalar(shared.Uint64BE(p.WorkerLimitHistoryStartHeight)))}
}

func validateWorkerLimitGenesis(gs GenesisState) error {
	// The rows may outlive the parameter: a chain that turned the history off keeps
	// the last ones, unread, until each is written again.
	operators := make(map[string]struct{}, len(gs.WorkerLimitHistories))
	for _, row := range gs.WorkerLimitHistories {
		if _, err := requireCanonicalNonEmpty("worker limit history operator_address", row.OperatorAddress); err != nil {
			return err
		}
		if _, known := operators[row.OperatorAddress]; known {
			return fmt.Errorf("duplicate worker limit history of %s", row.OperatorAddress)
		}
		operators[row.OperatorAddress] = struct{}{}
		if err := row.Validate(); err != nil {
			return fmt.Errorf("worker limit history of %s: %w", row.OperatorAddress, err)
		}
	}
	if len(gs.WorkerLimitTerms) > MaxWorkerLimitTerms {
		return fmt.Errorf("more than %d worker limit terms", MaxWorkerLimitTerms)
	}
	for i, terms := range gs.WorkerLimitTerms {
		if terms.EpochLengthBlocks == 0 || i > 0 && terms.Height < gs.WorkerLimitTerms[i-1].Height {
			return fmt.Errorf("worker limit terms %d are incomplete or out of order", i)
		}
	}
	return nil
}

func (r WorkerLimitHistoryState) Validate() error {
	if r.SinceHeight == 0 || uint64(len(r.Lows)) > WorkerLimitRanges || len(r.Pauses) > MaxWorkerLimitPauses {
		return fmt.Errorf("no start height or too many rows")
	}
	for i, low := range r.Lows {
		if low.StartHeight%WorkerLimitRangeBlocks != 0 || low.StartHeight > r.UpdatedHeight || i > 0 && low.StartHeight != r.Lows[i-1].StartHeight+WorkerLimitRangeBlocks {
			return fmt.Errorf("the ranges are not consecutive")
		}
	}
	for i, pause := range r.Pauses {
		ended := pause.EndHeight != 0
		if ended && pause.EndHeight < pause.StartHeight || !ended && i != len(r.Pauses)-1 || i > 0 && pause.StartHeight < r.Pauses[i-1].EndHeight {
			return fmt.Errorf("the pauses are out of order")
		}
	}
	return nil
}
