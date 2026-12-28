package keeper

import (
	"testing"

	"github.com/TrueOpen/node/x/task/types"
	"github.com/stretchr/testify/require"
)

func TestOmissionRootRequiresALeadForNewerRoots(t *testing.T) {
	for _, tc := range []struct {
		name           string
		height         uint64
		exact, allowed bool
	}{
		{name: "same height newer version", height: 120, allowed: true},
		{name: "lead before order", height: 121, allowed: true},
		{name: "one block less", height: 122},
		{name: "two blocks before order", height: 119 + omissionRootLeadBlocks},
		{name: "order height", height: 121 + omissionRootLeadBlocks},
		{name: "future root", height: 122 + omissionRootLeadBlocks},
		{name: "overflowing root", height: ^uint64(0)},
		{name: "exact committed root", height: 121 + omissionRootLeadBlocks, exact: true, allowed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchFixture(t)
			boundHeight := uint64(120)
			if tc.exact {
				boundHeight = tc.height
			}
			bound := &types.SignedHandraiseRootV1{ChainId: "dispatch-test", BuilderAddress: f.hub.builders[0], ServiceAuthorizationNonce: 1, RootHeight: boundHeight, RootVersion: 1, LeafCount: 1, Root: bytes32(0x70)}
			signDispatchTestMaterial(t, dispatchHandraiseRootMessageName, bound, f.hub.keys[bound.BuilderAddress], func(s []byte) { bound.BuilderServiceSignature = s })
			digest, err := dispatchMaterialDigest(dispatchHandraiseRootMessageName, bound)
			require.NoError(t, err)
			record := types.DispatchRecordState{BuilderAddress: bound.BuilderAddress, EarliestSubmitHeight: 121 + omissionRootLeadBlocks}
			round := &types.DispatchRoundV1{HandraiseRootDigest: digest[:]}
			evidence := *bound
			if !tc.exact {
				evidence.RootHeight, evidence.RootVersion, evidence.Root = tc.height, 2, bytes32(0x71)
				signDispatchTestMaterial(t, dispatchHandraiseRootMessageName, &evidence, f.hub.keys[bound.BuilderAddress], func(s []byte) { evidence.BuilderServiceSignature = s })
			}
			err = f.keeper.verifyOmissionRoot(f.ctx, record, round, &evidence, bound)
			if tc.allowed {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// The height a newer root is measured against belongs to the last round.
func TestNewerOmissionRootIsForTheLastRound(t *testing.T) {
	root := func(height, version uint64) *types.SignedHandraiseRootV1 {
		return &types.SignedHandraiseRootV1{RootHeight: height, RootVersion: version, Root: bytes32(byte(height))}
	}
	record := types.DispatchRecordState{EarliestSubmitHeight: 140, Rounds: []*types.DispatchRoundV1{{DispatchRound: 0}, {DispatchRound: 1}}}
	for _, tc := range []struct {
		name            string
		round           int
		bound, evidence *types.SignedHandraiseRootV1
		refused         bool
	}{
		{"newer than an earlier round", 0, root(100, 1), root(130, 2), true},
		{"newer than the last round", 1, root(100, 1), root(130, 2), false},
		{"the round's own", 0, nil, root(100, 1), false},
		{"the round's own, given twice", 0, root(100, 1), root(100, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := omissionRootOfRound(record, record.Rounds[tc.round], tc.bound, tc.evidence)
			require.Equal(t, tc.refused, err != nil, "%v", err)
		})
	}
}
