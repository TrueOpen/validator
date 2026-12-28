package types

import (
	"math"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"
)

func v4Params() HubParamsV2 {
	params := DefaultHubParams()
	params.SchemaVersion, params.Economics = HubParamsSchemaVersionV4, &EconomicsParamsV1{
		ModelRegistrationDeposit: AmountFromUint64(0), TreasuryAnnualSpendCap: AmountFromUint64(0), TreasuryLargeSpendAmount: AmountFromUint64(0),
	}
	return params
}

// The hash is the one of a body without the field until the field is set.
func TestWorkerLimitStartHeightIsFramedOnlyWhenSet(t *testing.T) {
	require.Zero(t, DefaultHubParams().WorkerLimitHistoryStartHeight)
	for _, params := range []HubParamsV2{DefaultHubParams(), v4Params()} {
		fields := CanonicalHubParamsTypedFields(params)
		earlier := len(fields)
		require.Nil(t, workerLimitCanonicalValues(params))
		unset, err := HubParamsHash("chain", 1, params)
		require.NoError(t, err)
		params.WorkerLimitHistoryStartHeight = 7
		require.Len(t, CanonicalHubParamsTypedFields(params), earlier+1)
		require.Equal(t, fields, CanonicalHubParamsTypedFields(params)[:earlier])
		set, err := HubParamsHash("chain", 1, params)
		require.NoError(t, err)
		require.NotEqual(t, unset, set)
	}
	require.ErrorContains(t, validateWorkerLimitParams(HubParamsV2{SchemaVersion: 3, WorkerLimitHistoryStartHeight: 1}), "requires Hub schema_version 4")
	require.NoError(t, validateWorkerLimitParams(HubParamsV2{SchemaVersion: 4, WorkerLimitHistoryStartHeight: 1}))
	require.ErrorContains(t, validateWorkerLimitParams(HubParamsV2{
		SchemaVersion: 4, WorkerLimitHistoryStartHeight: 1, DispatchWeight: DispatchWeightParamsV1{StakelessAdmission: true},
	}), "requires admission by bond")
}

func TestWorkerLimitHistoryStartsAtAHeightToCome(t *testing.T) {
	at := func(height uint64) HubParamsV2 { return HubParamsV2{WorkerLimitHistoryStartHeight: height} }
	for _, tc := range []struct {
		current, next uint64
		ok            bool
	}{{0, 0, true}, {0, 9, false}, {0, 10, false}, {0, 11, true}, {5, 5, true}, {5, 0, true}, {5, 6, false}, {5, 12, true}} {
		require.Equal(t, tc.ok, ValidateWorkerLimitTransition(at(tc.current), at(tc.next), 10) == nil, "%d to %d", tc.current, tc.next)
	}
}

// Seven ranges cover the longest record window wherever it starts in a range.
func TestWorkerLimitWindowCoversTheRecordWindow(t *testing.T) {
	for height := uint64(700); height < 1_000; height++ {
		require.LessOrEqual(t, WorkerLimitWindowStart(height), height-600)
	}
	require.Zero(t, WorkerLimitWindowStart(799))
	require.Equal(t, uint64(100), WorkerLimitWindowStart(800))
}

// limitModel is a second, slow account of the same rules. It evaluates the limits
// in every block and after every change, and keeps the lowest of each block.
type limitModel struct {
	bond      ServiceBondState
	bootstrap uint64
	used      map[uint64]uint64
	terms     []WorkerLimitTermsState
	// blocks and base number the periods: base + (height - from) / blocks.
	from, base, blocks uint64
	periods            []SettlementPeriodStart
	low                map[uint64][2]uint64
	paused             map[uint64]bool
	height             uint64
}

func (m *limitModel) period(height uint64) (uint64, bool) {
	if m.blocks == 0 {
		return 0, false
	}
	return m.base + (height-m.from)/m.blocks, true
}

func (m *limitModel) look() {
	terms := m.terms[len(m.terms)-1]
	bond := m.bond.ActiveBond
	if m.height/terms.EpochLengthBlocks < m.bond.EffectiveBondEpoch {
		bond = m.bond.EffectiveActiveBond
	}
	bond += m.bootstrap
	left := uint64(math.MaxUint64)
	if period, ok := m.period(m.height); ok && terms.WorkerQuotaPeriodValueBpsOfBond != 0 {
		quota := bond * uint64(terms.WorkerQuotaPeriodValueBpsOfBond) / 10_000
		left = quota - min(quota, m.used[period])
	}
	low, seen := m.low[m.height]
	if !seen {
		low = [2]uint64{math.MaxUint64, math.MaxUint64}
	}
	m.low[m.height] = [2]uint64{min(low[0], bond), min(low[1], left)}
	m.paused[m.height] = m.paused[m.height] || m.bond.DispatchPaused
}

func (m *limitModel) advance(blocks uint64) {
	for range blocks {
		m.height++
		if period, ok := m.period(m.height); ok {
			if last := m.periods[len(m.periods)-1]; last.Unset || last.Period != period {
				m.periods = append(m.periods, SettlementPeriodStart{Height: m.height, Period: period})
			}
		}
		delete(m.low, m.height-2_000)
		delete(m.paused, m.height-2_000)
		m.look()
	}
}

func (m *limitModel) source() WorkerLimitSource {
	return WorkerLimitSource{Bond: m.bond, Bootstrap: m.bootstrap, Terms: m.terms, Periods: m.periods,
		Used: func(period uint64) (uint64, error) { return m.used[period], nil }}
}

// TestWorkerLimitHistoryMatchesARecount makes random changes and compares every
// range of the row with a recount of its blocks after each one.
func TestWorkerLimitHistoryMatchesARecount(t *testing.T) {
	const steps = 120_000
	checks, tight, joined, silent := 0, 0, 0, 0
	kinds := map[int]int{}
	for seed := int64(0); seed < 40; seed++ {
		random := rand.New(rand.NewSource(seed))
		since := uint64(1 + random.Intn(400))
		m := &limitModel{
			height: since - 1, used: map[uint64]uint64{}, low: map[uint64][2]uint64{}, paused: map[uint64]bool{},
			bond:  ServiceBondState{Status: ServiceBondStatusActive, ActiveBond: 10_000, EffectiveActiveBond: 10_000},
			terms: []WorkerLimitTermsState{{Height: since, WorkerQuotaPeriodValueBpsOfBond: 5_000, EpochLengthBlocks: 130}},
			from:  0, blocks: 170,
		}
		first, _ := m.period(since)
		m.periods = []SettlementPeriodStart{{Height: since, Period: first}}
		m.advance(1)
		row := NewWorkerLimitHistory("operator", since, m.height, m.bond)
		// Ranges whose lowest value may be recorded too low: the funds ended in them
		// without a write, or a parameter changed in a block that a later write shares.
		// In that block the earlier parameters count along with the new ones.
		loose := map[uint64]bool{}
		joinedUntil, changedAt := uint64(0), uint64(0)
		for range steps / 40 {
			if random.Intn(3) != 0 {
				blocks := random.Intn(12)
				if random.Intn(40) == 0 {
					blocks = random.Intn(1_200)
				}
				m.advance(uint64(blocks))
			}
			terms := m.terms[len(m.terms)-1]
			before := m.source()
			kind := random.Intn(11)
			if kind == 0 && m.bootstrap == 0 {
				kind = 1
			}
			kinds[kind]++
			if m.height == changedAt {
				loose[m.height/WorkerLimitRangeBlocks] = true
			}
			if kind == 0 {
				// The funds end some blocks ago without a write.
				gone := max(row.UpdatedHeight+1, m.height-min(m.height, uint64(random.Intn(5))))
				m.bootstrap, before.Bootstrap = 0, 0
				for height := row.UpdatedHeight + 1; height <= m.height; height++ {
					loose[height/WorkerLimitRangeBlocks] = true
				}
				for height := gone; height <= m.height; height++ {
					saved := m.height
					m.height = height
					m.look()
					m.height = saved
				}
				silent++
			}
			require.NoError(t, row.Advance(before, m.height))
			switch kind {
			case 1: // An order is recorded.
				if period, ok := m.period(m.height); ok {
					m.used[period] += uint64(random.Intn(900))
				}
			case 2: // One settles for less, maybe of the period before.
				if period, ok := m.period(m.height); ok {
					period -= min(period, uint64(random.Intn(2)))
					m.used[period] -= uint64(random.Int63n(int64(m.used[period] + 1)))
				}
			case 3: // A slash or an unstake.
				taken := uint64(random.Intn(1_500))
				current := EffectiveActiveBond(m.bond, m.height/terms.EpochLengthBlocks)
				m.bond.ActiveBond -= min(taken, m.bond.ActiveBond)
				m.bond.EffectiveActiveBond = min(current, m.bond.ActiveBond)
			case 4: // A deposit, in force from the next epoch.
				epoch := m.height / terms.EpochLengthBlocks
				m.bond.EffectiveActiveBond = EffectiveActiveBond(m.bond, epoch)
				m.bond.ActiveBond += uint64(random.Intn(3_000))
				m.bond.EffectiveBondEpoch = epoch + 1
			case 5, 6: // A pause begins or ends.
				m.bond.DispatchPaused = !m.bond.DispatchPaused
			case 7: // A grant.
				m.bootstrap += uint64(1 + random.Intn(2_000))
			case 8: // A partial recall.
				if m.bootstrap > 1 {
					m.bootstrap -= uint64(random.Int63n(int64(m.bootstrap)))
				}
			case 9: // The parameters change.
				if random.Intn(8) == 0 {
					next := terms
					next.Height = m.height
					next.WorkerQuotaPeriodValueBpsOfBond = []uint32{0, 3_000, 5_000, 9_000}[random.Intn(4)]
					// Only an upgrade can change the length of an epoch.
					next.EpochLengthBlocks = []uint64{70, 130, 200}[random.Intn(3)]
					rows, err := AppendLimitTerms(m.terms, since, m.height, m.terms[0], next, func(row WorkerLimitTermsState) uint64 { return row.Height })
					require.NoError(t, err)
					m.terms, changedAt = rows, m.height
				}
			case 10: // The settlement period gets another length, or none.
				if random.Intn(8) == 0 {
					period, _ := m.period(m.height)
					highest := period
					for used := range m.used {
						highest = max(highest, used)
					}
					m.from, m.base, m.blocks = m.height, highest+1, []uint64{0, 90, 170}[random.Intn(3)]
					next, ok := m.period(m.height)
					m.periods = append(m.periods, SettlementPeriodStart{Height: m.height, Period: next, Unset: !ok, Changed: true})
					changedAt = m.height
				}
			}
			m.look()
			pauses := len(row.Pauses)
			require.NoError(t, row.Observe(m.source(), m.height))
			require.NoError(t, row.Validate())
			if pauses == MaxWorkerLimitPauses && len(row.Pauses) == pauses && row.Pauses[pauses-1].StartHeight == m.height {
				joinedUntil = max(joinedUntil, row.Pauses[0].EndHeight)
				joined++
			}

			window := max(since, WorkerLimitWindowStart(m.height))
			for start := window - window%WorkerLimitRangeBlocks; start <= m.height; start += WorkerLimitRangeBlocks {
				want, paused := [2]uint64{math.MaxUint64, math.MaxUint64}, false
				from, to := max(start, since), min(start+WorkerLimitRangeBlocks-1, m.height)
				for height := from; height <= to; height++ {
					low := m.low[height]
					want = [2]uint64{min(want[0], low[0]), min(want[1], low[1])}
					paused = paused || m.paused[height]
				}
				got := row.Between(from, to)
				checks++
				if loose[start/WorkerLimitRangeBlocks] {
					require.LessOrEqual(t, got.MinBond, want[0])
					require.LessOrEqual(t, got.MinQuotaLeft, want[1])
				} else {
					tight++
					require.Equal(t, want, [2]uint64{got.MinBond, got.MinQuotaLeft}, "seed %d range %d at %d", seed, start, m.height)
				}
				if got.MinBond == 0 {
					require.True(t, got.Paused)
				} else if from > joinedUntil {
					require.Equal(t, paused, got.Paused, "seed %d pauses in %d-%d at %d", seed, from, to, m.height)
				} else if paused {
					require.True(t, got.Paused)
				}
			}
		}
	}
	t.Logf("%d steps, %d ranges compared, %d of them for equality; %d silent ends of the funds, %d joined pauses; by kind %v", steps, checks, tight, silent, joined, kinds)
	require.Greater(t, tight, 100_000)
	require.Greater(t, silent, 1_000)
	require.Positive(t, joined)
	require.Len(t, kinds, 11)
}

// TestWorkerLimitHistoryWithoutWrites moves the limits by height alone, with changes
// that often share a block, and brings the row up to date only once.
func TestWorkerLimitHistoryWithoutWrites(t *testing.T) {
	const since, height = uint64(1_000), uint64(1_760)
	random := rand.New(rand.NewSource(1))
	compared, coinciding := 0, 0
	for range 8_000 {
		source := WorkerLimitSource{
			Bond: ServiceBondState{Status: ServiceBondStatusActive, ActiveBond: uint64(random.Intn(10_000)), EffectiveActiveBond: uint64(random.Intn(10_000)),
				EffectiveBondEpoch: uint64(5 + random.Intn(20))},
			Bootstrap: uint64(random.Intn(1_000)),
		}
		used := map[uint64]uint64{}
		source.Used = func(period uint64) (uint64, error) { return used[period], nil }
		next := func(at uint64) uint64 { return at + 10*uint64(1+random.Intn(40)) }
		for at := since; at <= height; at = next(at) {
			source.Terms = append(source.Terms, WorkerLimitTermsState{Height: at, EpochLengthBlocks: []uint64{70, 130, 200}[random.Intn(3)],
				WorkerQuotaPeriodValueBpsOfBond: []uint32{0, 3_000, 9_000}[random.Intn(3)]})
		}
		for at, period := since, uint64(1); at <= height; at, period = next(at), period+1 {
			source.Periods = append(source.Periods, SettlementPeriodStart{Height: at, Period: period, Unset: random.Intn(4) == 0, Changed: at > since && random.Intn(2) == 0})
			used[period] = uint64(random.Intn(6_000))
		}
		row := NewWorkerLimitHistory("operator", since, height, source.Bond)
		require.NoError(t, row.Advance(source, height))

		for start := since; start <= height; start += WorkerLimitRangeBlocks {
			want := [2]uint64{math.MaxUint64, math.MaxUint64}
			for at := start; at <= min(start+WorkerLimitRangeBlocks-1, height); at++ {
				var terms []WorkerLimitTermsState
				for i, row := range source.Terms {
					ended := i+1 < len(source.Terms) && source.Terms[i+1].Height < at
					if row.Height <= at && !ended {
						terms = append(terms, row)
					}
				}
				var periods []SettlementPeriodStart
				for i, row := range source.Periods {
					ended := i+1 < len(source.Periods) && (source.Periods[i+1].Height < at || source.Periods[i+1].Height == at && !source.Periods[i+1].Changed)
					if row.Height <= at && !ended {
						periods = append(periods, row)
					}
				}
				if len(terms) > 1 && len(periods) > 1 {
					coinciding++
				}
				for _, term := range terms {
					bond := source.Bond.ActiveBond
					if at/term.EpochLengthBlocks < source.Bond.EffectiveBondEpoch {
						bond = source.Bond.EffectiveActiveBond
					}
					bond += source.Bootstrap
					want[0] = min(want[0], bond)
					for _, period := range periods {
						if term.WorkerQuotaPeriodValueBpsOfBond != 0 && !period.Unset {
							quota := bond * uint64(term.WorkerQuotaPeriodValueBpsOfBond) / 10_000
							want[1] = min(want[1], quota-min(quota, used[period.Period]))
						}
					}
				}
			}
			got := row.Between(start, min(start+WorkerLimitRangeBlocks-1, height))
			require.Equal(t, want, [2]uint64{got.MinBond, got.MinQuotaLeft}, "range %d", start)
			compared++
		}
	}
	t.Logf("%d ranges compared, %d blocks with a change of both", compared, coinciding)
	require.Greater(t, coinciding, 500)
}

func TestWorkerLimitTermsAreBounded(t *testing.T) {
	at := func(row WorkerLimitTermsState) uint64 { return row.Height }
	var rows []WorkerLimitTermsState
	var err error
	for i := uint64(1); i < MaxWorkerLimitTerms; i++ {
		rows, err = AppendLimitTerms(rows, 1_000, 1_000+i, WorkerLimitTermsState{Height: 1_000}, WorkerLimitTermsState{Height: 1_000 + i}, at)
		require.NoError(t, err)
	}
	require.Len(t, rows, MaxWorkerLimitTerms)
	_, err = AppendLimitTerms(rows, 1_000, 1_100, WorkerLimitTermsState{}, WorkerLimitTermsState{Height: 1_100}, at)
	require.ErrorContains(t, err, "already changed 15 times")
	// Out of the window only the row that still held at its start is kept.
	rows, err = AppendLimitTerms(rows, 1_000, 3_000, WorkerLimitTermsState{}, WorkerLimitTermsState{Height: 3_000}, at)
	require.NoError(t, err)
	require.Equal(t, []uint64{1_015, 3_000}, []uint64{rows[0].Height, rows[1].Height})
	require.Len(t, LimitTermsBetween(rows, 2_500, 2_900, at), 1)
	require.Len(t, LimitTermsBetween(rows, 2_500, 3_000, at), 2)
	require.Len(t, LimitTermsBetween(rows, 3_001, 3_100, at), 1)
	// A history that began later does not use earlier rows.
	rows, err = AppendLimitTerms(rows, 4_000, 4_100, WorkerLimitTermsState{Height: 4_000}, WorkerLimitTermsState{Height: 4_100}, at)
	require.NoError(t, err)
	require.Equal(t, uint64(4_000), rows[0].Height)
	require.Len(t, rows, 2)
}

func TestWorkerLimitGenesisIsChecked(t *testing.T) {
	operator := "operator"
	good := WorkerLimitHistoryState{OperatorAddress: operator, SinceHeight: 5, UpdatedHeight: 250,
		Lows: []WorkerLimitLowState{{StartHeight: 100}, {StartHeight: 200}}, Pauses: []DispatchPauseSpanState{{StartHeight: 120, EndHeight: 130}, {StartHeight: 131}}}
	require.NoError(t, validateWorkerLimitGenesis(GenesisState{WorkerLimitHistories: []WorkerLimitHistoryState{good}}))
	require.ErrorContains(t, validateWorkerLimitGenesis(GenesisState{WorkerLimitHistories: []WorkerLimitHistoryState{good, good}}), "duplicate")
	for name, change := range map[string]func(*WorkerLimitHistoryState){
		"no start":        func(r *WorkerLimitHistoryState) { r.SinceHeight = 0 },
		"gap":             func(r *WorkerLimitHistoryState) { r.Lows[1].StartHeight, r.UpdatedHeight = 300, 350 },
		"not on a range":  func(r *WorkerLimitHistoryState) { r.Lows = []WorkerLimitLowState{{StartHeight: 150}} },
		"after update":    func(r *WorkerLimitHistoryState) { r.UpdatedHeight = 199 },
		"too many ranges": func(r *WorkerLimitHistoryState) { r.Lows = make([]WorkerLimitLowState, WorkerLimitRanges+1) },
		"two open pauses": func(r *WorkerLimitHistoryState) { r.Pauses[0].EndHeight = 0 },
		"pause ends early": func(r *WorkerLimitHistoryState) {
			r.Pauses = []DispatchPauseSpanState{{StartHeight: 120, EndHeight: 110}}
		},
	} {
		bad := good
		bad.Lows, bad.Pauses = append([]WorkerLimitLowState(nil), good.Lows...), append([]DispatchPauseSpanState(nil), good.Pauses...)
		change(&bad)
		require.Error(t, bad.Validate(), name)
	}
	require.Error(t, validateWorkerLimitGenesis(GenesisState{WorkerLimitTerms: []WorkerLimitTermsState{{Height: 2, EpochLengthBlocks: 1}, {Height: 1, EpochLengthBlocks: 1}}}))
	require.Error(t, validateWorkerLimitGenesis(GenesisState{WorkerLimitTerms: []WorkerLimitTermsState{{Height: 2}}}))
}
