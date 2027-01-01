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
	{&MsgCustodyTransfer{}, "trueopen/x/custody/MsgCustodyTransfer"},
	{&MsgCustodyAllocateBootstrap{}, "trueopen/x/custody/MsgCustodyAllocateBootstrap"},
	{&MsgCustodyRecallBootstrap{}, "trueopen/x/custody/MsgCustodyRecallBootstrap"},
	{&MsgCustodyClaimVested{}, "trueopen/x/custody/MsgCustodyClaimVested"},
	{&MsgCustodyBeneficiary{}, "trueopen/x/custody/MsgCustodyBeneficiary"},
	{&MsgCustodyBuilderPayee{}, "trueopen/x/custody/MsgCustodyBuilderPayee"},
	{&MsgCustodyCancelTimelocked{}, "trueopen/x/custody/MsgCustodyCancelTimelocked"},
	{&MsgCustodyAcceptCanceller{}, "trueopen/x/custody/MsgCustodyAcceptCanceller"},
	{&MsgCustodyExpediteUpgrade{}, "trueopen/x/custody/MsgCustodyExpediteUpgrade"},
	{&MsgCustodyProposeEmergency{}, "trueopen/x/custody/MsgCustodyProposeEmergency"},
	{&MsgCustodyWithdrawEmergency{}, "trueopen/x/custody/MsgCustodyWithdrawEmergency"},
	{&MsgCustodyVetoEmergency{}, "trueopen/x/custody/MsgCustodyVetoEmergency"},
	{&MsgCustodyReviewPenalties{}, "trueopen/x/custody/MsgCustodyReviewPenalties"},
	{&MsgCustodyMint{}, "trueopen/x/custody/MsgCustodyMint"},
	{&MsgCustodyRemint{}, "trueopen/x/custody/MsgCustodyRemint"},
	{&MsgCustodyResumeIssuance{}, "trueopen/x/custody/MsgCustodyResumeIssuance"},
	{&MsgCustodySetIssuanceParams{}, "trueopen/x/custody/MsgCustodySetIssuanceParams"},
	{&MsgCustodyPauseIssuance{}, "trueopen/x/custody/MsgCustodyPauseIssuance"},
	{&MsgCustodyResolveSettlementReview{}, "trueopen/x/custody/MsgCustodyResolveSettlementReview"},
	{&MsgCustodyResolveConvictionReview{}, "trueopen/x/custody/MsgCustodyResolveConvictionReview"},
	{&MsgCustodyDismissFreezeCause{}, "trueopen/x/custody/MsgCustodyDismissFreezeCause"},
	{&MsgCustodySetMembers{}, "trueopen/x/custody/MsgCustodySetMembers"},
	{&MsgCustodySetLimits{}, "trueopen/x/custody/MsgCustodySetLimits"},
	{&MsgCustodyApprove{}, "trueopen/x/custody/MsgCustodyApprove"},
	{&MsgCustodyCancel{}, "trueopen/x/custody/MsgCustodyCancel"},
	{&MsgCustodyHotWithdraw{}, "trueopen/x/custody/MsgCustodyHotWithdraw"},
}

// RegisterInterfaces registers the custody transaction messages.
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
}
