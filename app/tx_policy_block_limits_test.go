package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// What a proposer keeps for protocol messages, and for the answers of gateways among
// them. The proposal order (tx_policy_proposal.go) declares the same two functions:
// when it is merged this file no longer compiles, and these two have to go, so that
// the test checks the real ones.
func protocolShare(limit uint64) uint64 { return limit - limit/4 }

func gatewayAnswerShare(limit uint64) uint64 { return limit / 4 }

// The smallest block a mainnet may start with has room, in the share of its kind, for
// the largest message of every kind. A larger message would never go first.
func TestTheSmallestMainnetBlockFitsEveryProtocolMessage(t *testing.T) {
	params, block := hubtypes.RecommendedTxPolicyParams(), uint64(mainnetMinBlockGas)
	require.LessOrEqual(t, params.MaxExemptTxGasGateway, gatewayAnswerShare(block))
	largest := max(params.MaxExemptTxGasGateway, params.MaxDutyTxGasNode, params.MaxChallengeTxGas, params.MaxCustodyTxGas)
	for _, duty := range params.DutyGasCaps {
		largest = max(largest, duty.Gas)
	}
	require.LessOrEqual(t, largest, protocolShare(block))
	require.LessOrEqual(t, hubtypes.RecommendedV1MaxBypassGasPerBlock, protocolShare(block))
}
