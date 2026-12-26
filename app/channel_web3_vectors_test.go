package app

import (
	"encoding/hex"
	"testing"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	cosmoseip712 "github.com/cosmos/evm/ethereum/eip712"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

// TestChannelMessagesMatchWireSigningVectors compares the sign document and the
// EIP-712 digest of the channel messages with Wire's
// testdata/stakebook/v1/wallet_messages_amino_v1.json. Releases withhold that
// file, so the expected values are written here.
func TestChannelMessagesMatchWireSigningVectors(t *testing.T) {
	const (
		walletA = "trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz"
		walletB = "trueopen1crqu9s7ychrv0jxfet9uenwwelgdr5knutsmxe"
	)
	application := newTestApp(t)
	extension, err := codectypes.NewAnyWithValue(&cosmoseip712.ExtensionOptionsWeb3Tx{TypedDataChainID: 424242})
	require.NoError(t, err)
	for _, tc := range []struct {
		name    string
		msg     sdk.Msg
		signDoc string
		digest  string
	}{
		{
			name:    "deposit_channel_for_beneficiary",
			msg:     &stakebooktypes.MsgDepositRealStake{Amount: shared.NewAmount(1500000000), BeneficiaryAddress: walletB, DepositorAddress: walletA, Role: 4},
			signDoc: `{"account_number":"7","chain_id":"trueopen-golden-1","fee":{"amount":[{"amount":"12345","denom":"uto1"}],"gas":"200000"},"memo":"","msgs":[{"type":"trueopen/x/stakebook/MsgDepositRealStake","value":{"amount":{"atomic_units":"1500000000"},"beneficiary_address":"trueopen1crqu9s7ychrv0jxfet9uenwwelgdr5knutsmxe","depositor_address":"trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz","role":4}}],"sequence":"9"}`,
			digest:  "a19b13fe1478ac2b415bc2a204f54247a73dbe870c820d762461cf4a89079376",
		},
		{
			name:    "deposit_gpu",
			msg:     &stakebooktypes.MsgDepositRealStake{Amount: shared.NewAmount(300000000000), DepositorAddress: walletA, Role: 1},
			signDoc: `{"account_number":"7","chain_id":"trueopen-golden-1","fee":{"amount":[{"amount":"12345","denom":"uto1"}],"gas":"200000"},"memo":"","msgs":[{"type":"trueopen/x/stakebook/MsgDepositRealStake","value":{"amount":{"atomic_units":"300000000000"},"depositor_address":"trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz","role":1}}],"sequence":"9"}`,
			digest:  "cdf6e47ff2c030848e28472bebbc03b87652e31c4e25a51725c13c671de9e709",
		},
		{
			name:    "request_unbond",
			msg:     &stakebooktypes.MsgRequestUnbond{Amount: shared.NewAmount(5000000), OwnerAddress: walletA, Role: 3},
			signDoc: `{"account_number":"7","chain_id":"trueopen-golden-1","fee":{"amount":[{"amount":"12345","denom":"uto1"}],"gas":"200000"},"memo":"","msgs":[{"type":"trueopen/x/stakebook/MsgRequestUnbond","value":{"amount":{"atomic_units":"5000000"},"owner_address":"trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz","role":3}}],"sequence":"9"}`,
			digest:  "549b9ffb0230adc5d59d7b6026edfa01061bdd7c7cb304b95b167fb07b90b04e",
		},
		{
			name:    "withdraw_unbonded",
			msg:     &stakebooktypes.MsgWithdrawUnbonded{OwnerAddress: walletA},
			signDoc: `{"account_number":"7","chain_id":"trueopen-golden-1","fee":{"amount":[{"amount":"12345","denom":"uto1"}],"gas":"200000"},"memo":"","msgs":[{"type":"trueopen/x/stakebook/MsgWithdrawUnbonded","value":{"owner_address":"trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz"}}],"sequence":"9"}`,
			digest:  "dd80062761d56b979bb8fd3f52c359bf0fe2514a49532f1f40e6a8e294b3ef6e",
		},
		{
			name:    "propose_payer",
			msg:     &stakebooktypes.MsgProposePayer{ChannelAddress: walletA, PayerAddress: walletB},
			signDoc: `{"account_number":"7","chain_id":"trueopen-golden-1","fee":{"amount":[{"amount":"12345","denom":"uto1"}],"gas":"200000"},"memo":"","msgs":[{"type":"trueopen/x/stakebook/MsgProposePayer","value":{"channel_address":"trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz","payer_address":"trueopen1crqu9s7ychrv0jxfet9uenwwelgdr5knutsmxe"}}],"sequence":"9"}`,
			digest:  "8b854785d56d928a6d9f847cbc2dda869ca39d3ce020165da4fa316f814d864f",
		},
		{
			name:    "accept_payer",
			msg:     &stakebooktypes.MsgAcceptPayer{ChannelAddress: walletB, PayerAddress: walletA},
			signDoc: `{"account_number":"7","chain_id":"trueopen-golden-1","fee":{"amount":[{"amount":"12345","denom":"uto1"}],"gas":"200000"},"memo":"","msgs":[{"type":"trueopen/x/stakebook/MsgAcceptPayer","value":{"channel_address":"trueopen1crqu9s7ychrv0jxfet9uenwwelgdr5knutsmxe","payer_address":"trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz"}}],"sequence":"9"}`,
			digest:  "390b85b3c3b8c7ec7e5e23eba65a26f73554d1cb62cc8bd55db524eeca1e7796",
		},
		{
			name:    "unbind_payer",
			msg:     &stakebooktypes.MsgUnbindPayer{ChannelAddress: walletB, PayerAddress: walletA, SenderAddress: walletA},
			signDoc: `{"account_number":"7","chain_id":"trueopen-golden-1","fee":{"amount":[{"amount":"12345","denom":"uto1"}],"gas":"200000"},"memo":"","msgs":[{"type":"trueopen/x/stakebook/MsgUnbindPayer","value":{"channel_address":"trueopen1crqu9s7ychrv0jxfet9uenwwelgdr5knutsmxe","payer_address":"trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz","sender_address":"trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz"}}],"sequence":"9"}`,
			digest:  "a97573996ecc544b435ee7dd37be5d1340b57deae7d046819bed1eedc1fd8371",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			builder := application.TxConfig().NewTxBuilder()
			require.NoError(t, builder.SetMsgs(tc.msg))
			builder.SetFeeAmount(sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 12345)))
			builder.SetGasLimit(200_000)
			builder.(interface{ SetExtensionOptions(...*codectypes.Any) }).SetExtensionOptions(extension)
			doc, err := canonicalAminoSignDoc(application.LegacyAmino(), "trueopen-golden-1", 7, 9, builder.GetTx())
			require.NoError(t, err)
			require.Equal(t, tc.signDoc, string(doc))
			typed, err := buildWeb3TypedData(424242, doc)
			require.NoError(t, err)
			digest, err := web3TypedDataHash(typed)
			require.NoError(t, err)
			require.Equal(t, tc.digest, hex.EncodeToString(digest))
		})
	}
}
