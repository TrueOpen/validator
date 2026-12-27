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
	{&MsgQueueTimelocked{}, "trueopen/x/timelock/MsgQueueTimelocked"},
	{&MsgCancelTimelocked{}, "trueopen/x/timelock/MsgCancelTimelocked"},
	{&MsgAcceptTimelockCanceller{}, "trueopen/x/timelock/MsgAcceptTimelockCanceller"},
	{&MsgSignEmergencyUpgrade{}, "trueopen/x/timelock/MsgSignEmergencyUpgrade"},
	{&MsgUpdateTimelockParams{}, "trueopen/x/timelock/MsgUpdateTimelockParams"},
}

// RegisterInterfaces registers the timelock transaction messages.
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
	cdc.RegisterConcrete(&TimelockParamsV1{}, "trueopen/x/timelock/TimelockParamsV1", nil)
}
