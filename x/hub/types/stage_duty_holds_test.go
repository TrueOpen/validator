package types

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStageDutyHoldsSettle(t *testing.T) {
	exact := StageDutyHolds{Counted: map[string]uint32{"a": 2}}
	open := StageDutyHolds{Counted: map[string]uint32{"a": 2}, Possible: map[string]uint32{"a": 1}, Unattributed: 1}
	for _, testCase := range []struct {
		holds       StageDutyHolds
		operator    string
		count, want uint32
	}{
		{exact, "a", 1, 2}, {exact, "a", 2, 2}, {exact, "a", 9, 2}, {exact, "b", 1, 0},
		{open, "a", 1, 2}, {open, "a", 3, 3}, {open, "a", 4, 4}, {open, "a", 9, 4},
		{open, "b", 0, 0}, {open, "b", 1, 1}, {open, "b", 5, 1},
		{StageDutyHolds{Counted: map[string]uint32{"a": math.MaxUint32}, Unattributed: 1}, "a", 0, math.MaxUint32},
	} {
		require.Equal(t, testCase.want, testCase.holds.Settle(testCase.operator, testCase.count))
	}
}
