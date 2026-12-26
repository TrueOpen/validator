package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStartNeedsAVrfKeyOnAProductionChain(t *testing.T) {
	empty, withKey, broken := t.TempDir(), t.TempDir(), t.TempDir()
	for _, home := range []string{empty, withKey, broken} {
		require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o755))
	}
	_, err := SaveVrfKeyFile(vrfKeyPath(withKey))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(vrfKeyPath(broken), []byte("{}"), 0o600))

	for _, tc := range []struct {
		name         string
		mainnetBuild bool
		chainID      string
		home         string
		required     bool
		refused      bool
	}{
		{"production chain, no key", false, "trueopen-1", empty, true, true},
		{"production chain, unusable key", false, "trueopen-1", broken, true, true},
		{"production chain, key", false, "trueopen-1", withKey, true, false},
		{"production chain, node that never proposes", false, "trueopen-1", empty, false, false},
		{"public testnet", false, "trueopen-testnet-1", empty, true, false},
		{"test chain", false, "trueopen-localnet-1", empty, true, false},
		{"mainnet build on the testnet", true, "trueopen-testnet-1", empty, true, true},
		{"mainnet build, node that never proposes", true, "trueopen-1", empty, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkVrfKeyForStart(tc.mainnetBuild, tc.chainID, tc.home, tc.required)
			if tc.refused {
				require.ErrorContains(t, err, "no usable VRF key")
				require.ErrorContains(t, err, "vrf-key-required = false")
				return
			}
			require.NoError(t, err)
		})
	}
}
