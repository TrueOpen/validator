package keeper

import (
	"cosmossdk.io/collections"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// ModelKey is a model id and its profile version.
type ModelKey = collections.Pair[shared.Hash32Key, uint32]

var modelKeyCodec = collections.PairKeyCodec(shared.Hash32KeyCodec, collections.Uint32Key)

func modelKey(modelID []byte, profileVersion uint32) ModelKey {
	return collections.Join(modelID, profileVersion)
}
