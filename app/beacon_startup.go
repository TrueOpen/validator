package app

import (
	"fmt"

	shieldtypes "github.com/TrueOpen/node/x/shield/types"
)

// CheckVrfKeyForStart refuses to start a node that is expected to propose
// blocks but has no usable VRF hot key. Every block such a node proposes is
// rejected by the others, and nothing but a log line would say so.
//
// It applies to every chain that is neither a test chain nor the public testnet,
// and on any chain to a binary built with `-tags mainnet`. Nodes that never
// propose set [beacon] vrf-key-required = false in app.toml.
//
// The check is local. Whether a proposal is accepted depends only on the
// committed vrf_required_from_height, never on the build.
func CheckVrfKeyForStart(chainID, nodeHome string, vrfKeyRequired bool) error {
	return checkVrfKeyForStart(mainnetBuild, chainID, nodeHome, vrfKeyRequired)
}

func checkVrfKeyForStart(mainnetBuild bool, chainID, nodeHome string, vrfKeyRequired bool) error {
	if !vrfKeyRequired || (!mainnetBuild && !shieldtypes.RequiresMainnetSafeguards(chainID)) {
		return nil
	}
	if _, err := LoadFileVrfProposerSigner(vrfKeyPath(nodeHome)); err != nil {
		return fmt.Errorf("no usable VRF key, so this node could not produce blocks on chain %q: %w. "+
			"A validator creates the key with `noded beacon vrf-keygen` and registers its public key. "+
			"A node that never proposes sets vrf-key-required = false under [beacon] in app.toml", chainID, err)
	}
	return nil
}
