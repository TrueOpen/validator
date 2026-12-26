package keeper

import (
	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	"github.com/cosmos/cosmos-sdk/codec"

	"github.com/TrueOpen/node/x/timelock/types"
)

// queueKey is (executable_time, operation id), so the queue runs in the order
// the operations fall due and, within one second, in the order they were queued.
type queueKey = collections.Pair[uint64, uint64]

func queueKeyOf(operation types.QueuedOperation) queueKey {
	return collections.Join(operation.ExecutableTime, operation.Id)
}

// operationCodec stores the same bytes as codec.CollValue but leaves the
// messages packed when it reads. An operation holding a message type a later
// binary dropped can then still be read, and fails instead of staying at the
// head of the queue forever.
type operationCodec struct {
	collcodec.ValueCodec[types.QueuedOperation]
}

func newOperationCodec(cdc codec.BinaryCodec) operationCodec {
	return operationCodec{codec.CollValue[types.QueuedOperation](cdc)}
}

func (operationCodec) Decode(bz []byte) (types.QueuedOperation, error) {
	var operation types.QueuedOperation
	err := operation.Unmarshal(bz)
	return operation, err
}
