package types

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/require"
)

// The digest equals the published vector of
// testdata/v1/task/builder_confirmation_v1.json for an OUTPUT object.
func TestOutputStorageConfirmationDigestMatchesTheWireVector(t *testing.T) {
	const builder = "trueopen1wltmkp6cpvulh9ya7z0hhw0cpgwsvsdccd5man"
	hash := func(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }
	receipt := InferReceiptV3{TaskId: hash(0x11), TaskHash: hash(0x22), OutputHash: hash(0x44), OutputSizeBytes: 1024}
	confirmation := OutputStorageConfirmationV1{ServiceAuthorizationNonce: 7, RetentionUntilHeight: 5000}
	digest, err := OutputStorageConfirmationDigest("trueopen-golden-1", builder, hash(0x33), receipt, confirmation)
	require.NoError(t, err)
	require.Equal(t, "ad8927da7d82c0a0d9cd4d6f7afbc665ec5189715346622abda27471b02082e5", hex.EncodeToString(digest[:]))

	for name, call := range map[string]func() error{
		"no nonce": func() error {
			_, err := OutputStorageConfirmationDigest("c", builder, hash(0x33), receipt, OutputStorageConfirmationV1{RetentionUntilHeight: 1})
			return err
		},
		"no retention": func() error {
			_, err := OutputStorageConfirmationDigest("c", builder, hash(0x33), receipt, OutputStorageConfirmationV1{ServiceAuthorizationNonce: 1})
			return err
		},
		"no session": func() error {
			_, err := OutputStorageConfirmationDigest("c", builder, nil, receipt, confirmation)
			return err
		},
		"no operator": func() error {
			_, err := OutputStorageConfirmationDigest("c", "", hash(0x33), receipt, confirmation)
			return err
		},
	} {
		require.Error(t, call(), name)
	}
}
