package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	storageConfirmationSchemaVersionV1 = uint32(1)
	// taskDataObjectKindOutput is nexus.v1 TASK_DATA_OBJECT_KIND_OUTPUT.
	taskDataObjectKindOutput = uint32(2)
)

// OutputStorageConfirmationDigest is the signing digest of a Task Builder's
// nexus.v1.BuilderStorageConfirmationV1 over the OUTPUT object of receipt. The
// chain knows every signed field but the three that confirmation carries.
func OutputStorageConfirmationDigest(chainID, builder string, sessionID []byte, receipt InferReceiptV3, confirmation OutputStorageConfirmationV1) ([32]byte, error) {
	if confirmation.ServiceAuthorizationNonce == 0 || confirmation.RetentionUntilHeight == 0 || receipt.OutputSizeBytes == 0 {
		return [32]byte{}, fmt.Errorf("storage confirmation has no nonce, retention or size")
	}
	chain, err := canonicalUTF8Field("chain_id", chainID)
	if err != nil {
		return [32]byte{}, err
	}
	operator, err := CanonicalOperatorAddressBytes("builder_operator_address", builder)
	if err != nil {
		return [32]byte{}, err
	}
	hashes := make([][]byte, 0, 4)
	for _, field := range []struct {
		name  string
		value []byte
	}{{"task_hash", receipt.TaskHash}, {"session_id", sessionID}, {"task_id", receipt.TaskId}, {"output_hash", receipt.OutputHash}} {
		hash, err := canonicalHash32(field.name, field.value)
		if err != nil {
			return [32]byte{}, err
		}
		hashes = append(hashes, hash)
	}
	object, err := shared.FlatCanonicalFrameV1(
		hashes[0], hashes[1], hashes[2],
		shared.EnumBE(taskDataObjectKindOutput),
		hashes[3],
		shared.EnumBE(0),   // evidence_producer_kind
		shared.Uint32BE(0), // verify_round
		[]byte{0},          // producer_operator is absent
		shared.EnumBE(0),   // evidence_kind
	).Bytes()
	if err != nil {
		return [32]byte{}, err
	}
	return canonicalTaskDigestV1(
		shared.DomainBuilderStorageConfirmationV2,
		shared.Uint32BE(storageConfirmationSchemaVersionV1),
		chain,
		operator,
		shared.Uint64BE(confirmation.ServiceAuthorizationNonce),
		object,
		shared.Uint64BE(receipt.OutputSizeBytes),
		shared.Uint64BE(0), // artifact_total_size_bytes
		shared.Uint64BE(confirmation.RetentionUntilHeight),
	)
}
