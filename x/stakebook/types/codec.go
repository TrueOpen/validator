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
	{&MsgDepositRealStake{}, "trueopen/x/stakebook/MsgDepositRealStake"},
	{&MsgRequestUnbond{}, "trueopen/x/stakebook/MsgRequestUnbond"},
	{&MsgWithdrawUnbonded{}, "trueopen/x/stakebook/MsgWithdrawUnbonded"},
	{&MsgProposePayer{}, "trueopen/x/stakebook/MsgProposePayer"},
	{&MsgAcceptPayer{}, "trueopen/x/stakebook/MsgAcceptPayer"},
	{&MsgUnbindPayer{}, "trueopen/x/stakebook/MsgUnbindPayer"},
	{&MsgDelegate{}, "trueopen/x/stakebook/MsgDelegate"},
	{&MsgUndelegate{}, "trueopen/x/stakebook/MsgUndelegate"},
	{&MsgRedelegate{}, "trueopen/x/stakebook/MsgRedelegate"},
	{&MsgEditCommission{}, "trueopen/x/stakebook/MsgEditCommission"},
	{&MsgSetDelegationClosed{}, "trueopen/x/stakebook/MsgSetDelegationClosed"},
	{&MsgSetAutoCompound{}, "trueopen/x/stakebook/MsgSetAutoCompound"},
	{&MsgAllocateBootstrap{}, "trueopen/x/stakebook/MsgAllocateBootstrap"},
	{&MsgRecallBootstrap{}, "trueopen/x/stakebook/MsgRecallBootstrap"},
	{&MsgRemoveBlacklistEntry{}, "trueopen/x/stakebook/MsgRemoveBlacklistEntry"},
	{&MsgResumeGatewayDispatch{}, "trueopen/x/stakebook/MsgResumeGatewayDispatch"},
	{&MsgResolveGatewayPenalty{}, "trueopen/x/stakebook/MsgResolveGatewayPenalty"},
	{&MsgUpdateStakebookParams{}, "trueopen/x/stakebook/MsgUpdateStakebookParams"},
}

// RegisterInterfaces registers the stakebook transaction messages.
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
	cdc.RegisterConcrete(&StakebookParamsV1{}, "trueopen/x/stakebook/StakebookParamsV1", nil)
}
