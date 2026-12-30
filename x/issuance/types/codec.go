package types

import (
	sdkcodec "github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/msgservice"
)

// RegisterInterfaces registers the issuance transaction messages.
func RegisterInterfaces(registrar codectypes.InterfaceRegistry) {
	registrar.RegisterImplementations((*sdk.Msg)(nil), &MsgBurn{})
	msgservice.RegisterMsgServiceDesc(registrar, &_Msg_serviceDesc)
}

// RegisterLegacyAminoCodec binds the amino name Wire declares.
func RegisterLegacyAminoCodec(cdc *sdkcodec.LegacyAmino) {
	cdc.RegisterConcrete(&MsgBurn{}, "trueopen/x/issuance/MsgBurn", nil)
}
