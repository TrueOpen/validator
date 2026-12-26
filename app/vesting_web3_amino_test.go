package app

import (
	"encoding/hex"
	"testing"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	cosmoseip712 "github.com/cosmos/evm/ethereum/eip712"
	"github.com/stretchr/testify/require"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
)

// TestVestingWalletMessagesMatchWire compares the three vesting messages with
// the cases of wire testdata/emission/v1/wallet_messages_amino_v1.json.
func TestVestingWalletMessagesMatchWire(t *testing.T) {
	const (
		signer = "trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz"
		next   = "trueopen1crqu9s7ychrv0jxfet9uenwwelgdr5knutsmxe"
		head   = `{"account_number":"7","chain_id":"trueopen-golden-1","fee":{"amount":[{"amount":"12345","denom":"uto1"}],"gas":"200000"},"memo":"","msgs":[`
		tail   = `],"sequence":"9"}`
	)
	application := bootAppMinimal(t)
	ext, err := codectypes.NewAnyWithValue(&cosmoseip712.ExtensionOptionsWeb3Tx{TypedDataChainID: 424242})
	require.NoError(t, err)
	for name, tc := range map[string]struct {
		msg               sdk.Msg
		signDoc, signHash string
	}{
		"claim_vested": {
			&emissiontypes.MsgClaimVested{BeneficiaryAddress: signer, GrantId: 3},
			`{"type":"trueopen/x/emission/MsgClaimVested","value":{"beneficiary_address":"` + signer + `","grant_id":"3"}}`,
			"53cfb8b0b3dc4605f329f15e165f57e371f08e0f5cb4df67b861be8db4ab73cd",
		},
		"propose_beneficiary": {
			&emissiontypes.MsgProposeBeneficiary{BeneficiaryAddress: signer, GrantId: 3, NewBeneficiaryAddress: next},
			`{"type":"trueopen/x/emission/MsgProposeBeneficiary","value":{"beneficiary_address":"` + signer + `","grant_id":"3","new_beneficiary_address":"` + next + `"}}`,
			"f70be7e99e7e14950eb28169318e542a499319743533dbfadb27bc4562846191",
		},
		"accept_beneficiary": {
			&emissiontypes.MsgAcceptBeneficiary{NewBeneficiaryAddress: signer, GrantId: 3},
			`{"type":"trueopen/x/emission/MsgAcceptBeneficiary","value":{"grant_id":"3","new_beneficiary_address":"` + signer + `"}}`,
			"6571bcc3af15999957032e1c27bded112befea87acd80cfc6bc914b4cf90b47a",
		},
	} {
		t.Run(name, func(t *testing.T) {
			builder := application.TxConfig().NewTxBuilder()
			require.NoError(t, builder.SetMsgs(tc.msg))
			builder.SetFeeAmount(sdk.NewCoins(sdk.NewInt64Coin("uto1", 12345)))
			builder.SetGasLimit(200_000)
			builder.(interface{ SetExtensionOptions(...*codectypes.Any) }).SetExtensionOptions(ext)
			doc, err := canonicalAminoSignDoc(application.LegacyAmino(), "trueopen-golden-1", 7, 9, builder.GetTx())
			require.NoError(t, err)
			require.Equal(t, head+tc.signDoc+tail, string(doc))
			typed, err := buildWeb3TypedData(424242, doc)
			require.NoError(t, err)
			digest, err := web3TypedDataHash(typed)
			require.NoError(t, err)
			require.Equal(t, tc.signHash, hex.EncodeToString(digest))
		})
	}
}
