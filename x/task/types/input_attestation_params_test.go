package types

import (
	"encoding/hex"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func attestationRows(rows ...[2]uint64) []*InputAttestationRowV1 {
	var list []*InputAttestationRowV1
	for _, row := range rows {
		list = append(list, &InputAttestationRowV1{EffectiveHeight: row[0], Mode: uint32(row[1]), AttestedRecordLagBlocks: 200})
	}
	return list
}

func TestInputAttestationScheduleIsHashedOnlyWhenSet(t *testing.T) {
	p := DefaultTaskParams()
	base := len(canonicalDispatchParamsFields(p.Dispatch))
	p.Dispatch.InputAttestationSchedule = []*InputAttestationRowV1{}
	hash, err := TaskParamsHashV1("late-unsubmitted", 1, p)
	require.NoError(t, err)
	require.Equal(t, lateUnsubmittedDefaultHash, hex.EncodeToString(hash))
	require.Len(t, canonicalDispatchParamsFields(p.Dispatch), base)

	p.Dispatch.InputAttestationSchedule = attestationRows([2]uint64{10, 1})
	require.Len(t, canonicalDispatchParamsFields(p.Dispatch), base+1)
	one := inputAttestationCanonicalFields(p.Dispatch)
	for _, change := range []func(*InputAttestationRowV1){
		func(r *InputAttestationRowV1) { r.EffectiveHeight++ },
		func(r *InputAttestationRowV1) { r.Mode = 0 },
		func(r *InputAttestationRowV1) { r.MaxUnwitnessedSkips++ },
		func(r *InputAttestationRowV1) { r.AttestedRecordLagBlocks++ },
		func(r *InputAttestationRowV1) { r.DispatchWalkMaxBlocks++ },
	} {
		p.Dispatch.InputAttestationSchedule = attestationRows([2]uint64{10, 1})
		change(p.Dispatch.InputAttestationSchedule[0])
		require.NotEqual(t, one, inputAttestationCanonicalFields(p.Dispatch))
	}
}

func TestInputAttestationScheduleValidation(t *testing.T) {
	full := func(last uint64) []*InputAttestationRowV1 {
		var rows [][2]uint64
		for i := uint64(1); i <= MaxInputAttestationRows; i++ {
			mode := i % 2
			if i > MaxInputAttestationRows-inputAttestationClosingRows {
				mode = 0
			}
			if i == MaxInputAttestationRows-inputAttestationClosingRows+1 {
				mode = last
			}
			rows = append(rows, [2]uint64{i, mode})
		}
		return attestationRows(rows...)
	}
	skips := attestationRows([2]uint64{10, 1})
	skips[0].MaxUnwitnessedSkips = 1
	lag := attestationRows([2]uint64{10, 1})
	lag[0].AttestedRecordLagBlocks = math.MaxUint64
	for _, tc := range []struct {
		name string
		rows []*InputAttestationRowV1
		want string
	}{
		{"empty", nil, ""},
		{"one row", attestationRows([2]uint64{10, 1}), ""},
		{"back to mode 0", attestationRows([2]uint64{10, 1}, [2]uint64{20, 0}, [2]uint64{30, 1}), ""},
		{"height zero", attestationRows([2]uint64{0, 1}), "must start at a block height"},
		{"same height", attestationRows([2]uint64{10, 1}, [2]uint64{10, 0}), "must start at a block height"},
		{"height out of range", attestationRows([2]uint64{math.MaxUint64, 1}), "must start at a block height"},
		{"nil row", []*InputAttestationRowV1{nil}, "must start at a block height"},
		{"two modes at once", attestationRows([2]uint64{10, 2}), "raise the mode by one"},
		{"unknown mode", attestationRows([2]uint64{10, 3}), "raise the mode by one"},
		{"mode 2", attestationRows([2]uint64{10, 1}, [2]uint64{20, 2}), "mode 2 is not supported"},
		{"skips", skips, "max_unwitnessed_skips is not supported"},
		{"lag out of range", lag, "out of range"},
		{"full list", full(0), ""},
		{"closing row with a mode", full(1), "must have mode 0"},
		{"too many rows", append(full(0), attestationRows([2]uint64{99, 0})...), "exceeds 64 rows"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := DefaultTaskParams()
			p.Dispatch.InputAttestationSchedule = tc.rows
			err := p.Validate()
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestInputAttestationAppend(t *testing.T) {
	current := attestationRows([2]uint64{10, 1}, [2]uint64{90, 0})
	changed := attestationRows([2]uint64{10, 1}, [2]uint64{95, 0})
	for _, tc := range []struct {
		name          string
		current, next []*InputAttestationRowV1
		want          string
	}{
		{"unchanged", current, attestationRows([2]uint64{10, 1}, [2]uint64{90, 0}), ""},
		{"first row", nil, attestationRows([2]uint64{100, 1}), ""},
		{"at the notice", current, append(attestationRows([2]uint64{10, 1}, [2]uint64{90, 0}), attestationRows([2]uint64{100, 1})...), ""},
		{"below the notice", current, append(attestationRows([2]uint64{10, 1}, [2]uint64{90, 0}), attestationRows([2]uint64{99, 1})...), "at height 100 or later"},
		{"row in the future changed", current, changed, "cannot change"},
		{"row removed", current, current[:1], "cannot be removed"},
		{"list removed", current, nil, "cannot be removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckInputAttestationAppend(tc.current, tc.next, 100)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestInputAttestationRowFor(t *testing.T) {
	p := DispatchParamsV1{InputAttestationSchedule: attestationRows([2]uint64{10, 1}, [2]uint64{20, 0})}
	for _, tc := range []struct{ earliest, bound, height, start uint64 }{
		{9, 0, 9, 0}, {10, 0, 10, 10}, {5, 12, 12, 10}, {19, 20, 20, 20}, {25, 3, 25, 20},
	} {
		row, height := p.InputAttestationRowFor(tc.earliest, tc.bound)
		require.Equal(t, tc.height, height)
		require.Equal(t, tc.start, row.EffectiveHeight)
	}
}

func TestAssignmentInputAttestationShape(t *testing.T) {
	for _, tc := range []struct {
		attested     bool
		issued, rule uint64
		valid        bool
	}{
		{false, 0, 0, true}, {false, 0, 90, true}, {false, 95, 90, true}, {true, 95, 90, true},
		{true, 0, 90, false}, {true, 95, 0, false}, {false, 95, 0, false}, {true, 101, 90, false},
	} {
		s := TaskAssignmentState{RecordHeight: 100, InputAttested: tc.attested, TicketIssueHeight: tc.issued, AttestationRuleHeight: tc.rule}
		require.Equal(t, tc.valid, s.validateInputAttestation() == nil, "%+v", tc)
	}
}
