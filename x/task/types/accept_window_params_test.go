package types

import (
	"encoding/hex"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func acceptWindowParams(expiry, window uint64) TaskParamsV1 {
	p := DefaultTaskParams()
	p.Dispatch.AcceptExpiryBlocks, p.Dispatch.WorkerRecordWindowBlocks = expiry, window
	return p
}

func TestAcceptWindowFieldsDoNotChangeARecordedBody(t *testing.T) {
	require.Equal(t, lateUnsubmittedDefaultHash, lateUnsubmittedHash(t, DefaultTaskParams()))
	unset, err := TaskParamsHashV1("late-unsubmitted", 1, acceptWindowParams(0, 0))
	require.NoError(t, err)
	require.Equal(t, lateUnsubmittedDefaultHash, hex.EncodeToString(unset))
	base := len(canonicalDispatchParamsFields(DefaultTaskParams().Dispatch))
	require.Len(t, canonicalDispatchParamsFields(acceptWindowParams(5, 10).Dispatch), base+2)
	require.NotEqual(t, acceptWindowCanonicalFields(acceptWindowParams(5, 10).Dispatch), acceptWindowCanonicalFields(acceptWindowParams(10, 5).Dispatch))
}

func TestAcceptWindowParams(t *testing.T) {
	deadline := DefaultTaskParams().Dispatch.RecordDeadlineBlocks
	for _, tc := range []struct {
		name           string
		expiry, window uint64
		valid          bool
	}{
		{"off", 0, 0, true},
		{"both", deadline / 2, deadline - deadline/2, true},
		{"expiry only", 5, 0, false},
		{"window only", 0, 5, false},
		{"longer than the record deadline", deadline / 2, deadline, false},
		{"overflow", math.MaxUint64, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := acceptWindowParams(tc.expiry, tc.window)
			require.Equal(t, tc.valid, p.Dispatch.validateAcceptWindow() == nil)
			// The rule stays off until a Worker can submit its own receipt.
			require.Equal(t, tc.name == "off", p.Validate() == nil)
		})
	}
}

func TestAcceptExpiryHeight(t *testing.T) {
	on := acceptWindowParams(5, 10).Dispatch
	require.Equal(t, uint64(105), on.AcceptExpiryHeight(100, 120))
	require.Equal(t, uint64(120), on.AcceptExpiryHeight(118, 120), "never past the record deadline")
	require.Equal(t, uint64(120), on.AcceptExpiryHeight(0, 120), "an accept without accept_height")
	require.Equal(t, uint64(120), on.AcceptExpiryHeight(math.MaxUint64, 120))
	require.Equal(t, uint64(120), acceptWindowParams(0, 0).Dispatch.AcceptExpiryHeight(100, 120))
}
