package types

import (
	sdkcodec "github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/msgservice"
)

// msgRegistrations pairs every transaction message with the exact amino.name
// Wire declares on it.
var msgRegistrations = []struct {
	message   sdk.Msg
	aminoName string
}{
	{&MsgClaimVested{}, "trueopen/x/emission/MsgClaimVested"},
	{&MsgProposeBeneficiary{}, "trueopen/x/emission/MsgProposeBeneficiary"},
	{&MsgAcceptBeneficiary{}, "trueopen/x/emission/MsgAcceptBeneficiary"},
	{&MsgClaimRewards{}, "trueopen/x/emission/MsgClaimRewards"},
	{&MsgUpdateEmissionParams{}, "trueopen/x/emission/MsgUpdateEmissionParams"},
	{&MsgSetWhitelistEntry{}, "trueopen/x/emission/MsgSetWhitelistEntry"},
	{&MsgSetSubsidyPayer{}, "trueopen/x/emission/MsgSetSubsidyPayer"},
	{&MsgSpendOverflowVault{}, "trueopen/x/emission/MsgSpendOverflowVault"},
	{&MsgProposeBuilderPayee{}, "trueopen/x/emission/MsgProposeBuilderPayee"},
	{&MsgAcceptBuilderPayee{}, "trueopen/x/emission/MsgAcceptBuilderPayee"},
}

// RegisterInterfaces registers the emission transaction messages.
func RegisterInterfaces(registrar codectypes.InterfaceRegistry) {
	for _, registration := range msgRegistrations {
		registrar.RegisterImplementations((*sdk.Msg)(nil), registration.message)
	}
	msgservice.RegisterMsgServiceDesc(registrar, &_Msg_serviceDesc)
}

// RegisterLegacyAminoCodec binds the amino names.
func RegisterLegacyAminoCodec(cdc *sdkcodec.LegacyAmino) {
	for _, registration := range msgRegistrations {
		cdc.RegisterConcrete(registration.message, registration.aminoName, nil)
	}
	cdc.RegisterConcrete(&EmissionParamsV1{}, "trueopen/x/emission/EmissionParamsV1", nil)
}
