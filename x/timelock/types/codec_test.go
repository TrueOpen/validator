package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEveryMessageHasAnAminoName fails when a transaction message is added to
// the service without its amino name.
func TestEveryMessageHasAnAminoName(t *testing.T) {
	require.Len(t, msgRegistrations, len(_Msg_serviceDesc.Methods))
}
