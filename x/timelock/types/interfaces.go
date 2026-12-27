package types

import (
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// The queued messages are Any values, so every type that holds them has to
// unpack them when it is decoded.
var (
	_ codectypes.UnpackInterfacesMessage = QueuedOperation{}
	_ codectypes.UnpackInterfacesMessage = MsgQueueTimelocked{}
	_ codectypes.UnpackInterfacesMessage = GenesisState{}
	_ codectypes.UnpackInterfacesMessage = QueryOperationResponse{}
	_ codectypes.UnpackInterfacesMessage = QueryOperationsResponse{}
)

func unpackMessages(unpacker codectypes.AnyUnpacker, messages []*codectypes.Any) error {
	for _, message := range messages {
		var msg sdk.Msg
		if err := unpacker.UnpackAny(message, &msg); err != nil {
			return err
		}
	}
	return nil
}

func (o QueuedOperation) UnpackInterfaces(unpacker codectypes.AnyUnpacker) error {
	return unpackMessages(unpacker, o.Messages)
}

func (m MsgQueueTimelocked) UnpackInterfaces(unpacker codectypes.AnyUnpacker) error {
	return unpackMessages(unpacker, m.Messages)
}

func unpackOperations(unpacker codectypes.AnyUnpacker, operations []QueuedOperation) error {
	for _, operation := range operations {
		if err := operation.UnpackInterfaces(unpacker); err != nil {
			return err
		}
	}
	return nil
}

func (gs GenesisState) UnpackInterfaces(unpacker codectypes.AnyUnpacker) error {
	return unpackOperations(unpacker, gs.Operations)
}

func (r QueryOperationResponse) UnpackInterfaces(unpacker codectypes.AnyUnpacker) error {
	return r.Operation.UnpackInterfaces(unpacker)
}

func (r QueryOperationsResponse) UnpackInterfaces(unpacker codectypes.AnyUnpacker) error {
	return unpackOperations(unpacker, r.Operations)
}
