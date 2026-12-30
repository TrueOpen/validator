package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestRetireServiceKeyRecordsHowTheKeyEnded(t *testing.T) {
	const next = uint64(100)
	for name, tc := range map[string]struct {
		status  types.ServiceKeyStatus
		revoked uint64
		retired uint64
		want    bool
	}{
		"ordinary rotation": {types.ServiceKeyStatusActive, 0, next, false},
		"revoked at 80":     {types.ServiceKeyStatusRevoked, 80, 80, true},
		"revoked at 100":    {types.ServiceKeyStatusRevoked, next, next, true},
	} {
		// The flag of an earlier generation never carries over.
		identity := participantIdentityState{AuthorizationNonce: 2, ServicePubkey: []byte{1}, ServiceKeyStatus: tc.status, RevokedHeight: tc.revoked, PreviousKeyRevoked: !tc.want}
		identity.retireServiceKey(next)
		require.Equal(t, tc.retired, identity.PreviousRetiredHeight, name)
		require.Equal(t, uint64(2), identity.PreviousAuthorizationNonce, name)
		require.Zero(t, identity.RevokedHeight, name)
		require.Equal(t, tc.want, identity.PreviousKeyRevoked, name)
		require.Equal(t, tc.want, serviceKeySnapshot(identity, shared.ParticipantTypeBuilder).PreviousRevoked, name)
	}
}
