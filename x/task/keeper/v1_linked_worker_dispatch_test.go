package keeper

import (
	"context"
	"testing"

	bech32codec "github.com/cosmos/cosmos-sdk/codec/address"
	sdk "github.com/cosmos/cosmos-sdk/types"
	secp "github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The refusal of a Worker that is linked to the Verifiers of its pair
// (WORKER_VERIFIERS_LINKED), through MsgRecordDispatch. The handler drops what a
// refused entry wrote, the pool snapshot it was judged by included, so these tests
// send the message and do not call the admission.

// linkedHub is the Hub of a chain without reference Verifiers, for the dispatch
// fixture: bond rows with a role and funders, and Verifiers that can check the model.
type linkedHub struct {
	*tc601RealSettlementHub
	rows map[string]hubtypes.ServiceBondState
}

func (h *linkedHub) V1VerifierBond(_ context.Context, operator string) (hubtypes.ServiceBondState, bool, error) {
	row, ok := h.rows[operator]
	return row, ok, nil
}

func (h *linkedHub) V1VerifierOwnBond(_ context.Context, operator string) (uint64, error) {
	return h.rows[operator].ActiveBond, nil
}

func (h *linkedHub) V1HubParams(context.Context) (hubtypes.HubParamsV2, error) {
	params := hubtypes.DefaultHubParams().WithV1C3Recommended()
	params.Service.EnforceThirdPartyValidatorMinerSep = false
	params.Service.ServiceBondMinInitial = shared.NewAmount(1)
	return params, nil
}

func (h *linkedHub) GetModelCapability(_ sdk.Context, provider sdk.AccAddress, modelID []byte) (hubtypes.ModelCapabilitySnapshot, bool) {
	return hubtypes.ModelCapabilitySnapshot{OperatorAddress: provider.String(), ModelID: modelID, InferenceCapability: true, VerificationCapability: true, CapabilityVersion: 1}, true
}

func (h *linkedHub) GetNodeJailStatus(sdk.Context, sdk.AccAddress, string) hubtypes.JailStatus {
	return hubtypes.JailStatusNone
}

func (h *linkedHub) GetNodeTombstone(sdk.Context, sdk.AccAddress) bool { return false }

// linkedFixture is a dispatch fixture on such a chain, with the threshold at four and
// four Verifiers in the Worker's environment class.
type linkedFixture struct {
	*dispatchFixture
	hub       *linkedHub
	modelID   []byte
	verifiers []string
}

func newLinkedFixture(t *testing.T) *linkedFixture {
	t.Helper()
	f := newDispatchFixtureAtHeight(t, claimLimitsFixtureHeight, func(p *types.TaskParamsV1) {
		v1 := p.WithV1Recommended(1)
		v1.Session.SessionWithdrawDelayBlocks = types.DefaultSessionWithdrawDelayBlocks
		v1.Verification.ForceReferenceMajority = false
		v1.Verification.MinIndependentVerifiersPure = 4
		*p = v1
	})
	realHub, modelID := useRealSettlementHub(t, f)
	hub := &linkedHub{tc601RealSettlementHub: realHub, rows: map[string]hubtypes.ServiceBondState{}}
	valCodec := bech32codec.NewBech32Codec(sdk.GetConfig().GetBech32ValidatorAddrPrefix())
	k := f.keeper
	k.hubKeeper = hub
	k = k.WithStakingKeeper(anchorStakingStub{codec: valCodec, powers: map[string]int64{}, consensus: map[string]bool{}})
	f.keeper = k
	requireV1Wired(t, f.keeper)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.NoError(t, params.Validate())
	require.NoError(t, f.keeper.v1EnsurePeriodSchedule(f.ctx, params))
	lf := &linkedFixture{dispatchFixture: f, hub: hub, modelID: modelID}
	hub.rows[f.worker] = hubtypes.ServiceBondState{OperatorAddress: f.worker, Status: hubtypes.ServiceBondStatus_SERVICE_BOND_STATUS_ACTIVE,
		RoleLock: hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_WORKER, BondVersion: 1, ActiveBond: 1_000, EffectiveActiveBond: 1_000}
	lf.declare(t, f.worker)
	for tag := byte(0xb1); tag <= 0xb4; tag++ {
		lf.addVerifier(t, tag)
	}
	return lf
}

func (f *linkedFixture) declare(t *testing.T, operator string) {
	t.Helper()
	_, err := NewMsgServerImpl(f.keeper).DeclareOperatorEnvClass(f.ctx, &types.MsgDeclareOperatorEnvClass{OperatorAddress: operator, EnvClassId: tc601EnvClass, ModelId: f.modelID})
	require.NoError(t, err)
}

// addVerifier registers an independent Verifier of the class, with a service key of
// its own.
func (f *linkedFixture) addVerifier(t *testing.T, tag byte) string {
	t.Helper()
	key := secp.PrivKeyFromBytes(bytes32(tag))
	address := shared.EVMAddressFromSecp256k1PublicKey(key.PubKey())
	operator, err := f.keeper.addressCodec.BytesToString(address[:])
	require.NoError(t, err)
	f.dispatchFixture.hub.keys[operator] = key
	f.hub.rows[operator] = hubtypes.ServiceBondState{OperatorAddress: operator, Status: hubtypes.ServiceBondStatus_SERVICE_BOND_STATUS_ACTIVE,
		RoleLock: hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER, BondVersion: 1, ActiveBond: 1_000, EffectiveActiveBond: 1_000}
	f.declare(t, operator)
	f.verifiers = append(f.verifiers, operator)
	return operator
}

// link gives the Worker and one Verifier a common bond funder.
func (f *linkedFixture) link(t *testing.T, verifier string) {
	t.Helper()
	funder, err := f.keeper.addressCodec.BytesToString(bytes32(0xf1)[:20])
	require.NoError(t, err)
	for _, operator := range []string{f.worker, verifier} {
		row := f.hub.rows[operator]
		row.BondFunderAddresses = []string{funder}
		f.hub.rows[operator] = row
	}
}

func (f *linkedFixture) cover(t *testing.T) *types.QueryV1VerifierCoverResponse {
	t.Helper()
	response, err := NewQueryServerImpl(f.keeper).V1VerifierCover(f.ctx, &types.QueryV1VerifierCoverRequest{ModelId: f.modelID, WorkerAddress: f.worker})
	require.NoError(t, err)
	return response
}

func (f *linkedFixture) storedSnapshotHeight(t *testing.T) uint64 {
	t.Helper()
	snapshot, found, err := f.keeper.v1LatestPoolSnapshot(f.ctx, f.modelID, tc601EnvClass)
	require.NoError(t, err)
	require.True(t, found)
	return snapshot.Height
}

func (f *linkedFixture) requireLinkedRefusal(t *testing.T, entry *types.DispatchEntryV1, result *types.BatchItemResultV1) {
	t.Helper()
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, result.Status)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WORKER_VERIFIERS_LINKED, result.RejectCode)
	has, err := f.keeper.TaskCore.Has(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.False(t, has, "a refused record leaves no task")
	require.Empty(t, f.dispatchFixture.hub.roleFaults, "the refusal is no fault of the Worker")
	require.Empty(t, f.dispatchFixture.hub.ineligibleCounts, "and no performance count")
	backlog, err := f.keeper.v1Backlog(f.ctx, f.modelID, tc601EnvClass)
	require.NoError(t, err)
	require.False(t, backlog.PausedNewDispatch)
	require.Zero(t, backlog.UncoveredSinceHeight, "the pair is not paused")
}

// A record to a Worker that shares an address with a Verifier of a pair at the
// threshold is refused, and the refusal leaves no pool snapshot behind. The query
// answers as that admission did, and as the next one will, from the first refusal
// on; nothing it reads is stored.
func TestTheCoverQueryAnswersAsTheRefusedRecordDid(t *testing.T) {
	f := newLinkedFixture(t)
	first := uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight())
	_, result := f.recordResult(t, 0)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, result.RejectCode.String())
	answer := f.cover(t)
	require.Equal(t, uint32(4), answer.Entities)
	require.Equal(t, uint32(4), answer.EntitiesApartFromWorker)
	require.Equal(t, uint32(4), answer.RequiredEntities)
	require.False(t, answer.WorkerRefused)
	require.Equal(t, first, answer.SnapshotHeight)
	require.Equal(t, first, f.storedSnapshotHeight(t))

	f.link(t, f.verifiers[3])
	for _, height := range []uint64{first + types.V1PoolSnapshotIntervalBlocks, first + types.V1PoolSnapshotIntervalBlocks + 9} {
		dispatchFixtureHeight(f.dispatchFixture, height)
		entry, result := f.recordResult(t, 1)
		f.requireLinkedRefusal(t, entry, result)
		require.Equal(t, first, f.storedSnapshotHeight(t), "the snapshot of a refused record is dropped with it")
		answer = f.cover(t)
		require.True(t, answer.WorkerRefused, "the query answers as the admission did at height %d", height)
		require.Equal(t, uint32(4), answer.Entities)
		require.Equal(t, uint32(3), answer.EntitiesApartFromWorker)
		require.Equal(t, height, answer.SnapshotHeight, "the snapshot the admission takes at this height")
		require.Equal(t, first, f.storedSnapshotHeight(t), "the query stores nothing")
	}

	// A fifth Verifier: four are apart from the Worker again, for the query and for
	// the record alike.
	f.addVerifier(t, 0xb5)
	height := first + types.V1PoolSnapshotIntervalBlocks + 20
	dispatchFixtureHeight(f.dispatchFixture, height)
	answer = f.cover(t)
	require.False(t, answer.WorkerRefused)
	require.Equal(t, uint32(5), answer.Entities)
	require.Equal(t, uint32(4), answer.EntitiesApartFromWorker)
	_, result = f.recordResult(t, 1)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, result.RejectCode.String())
	require.Equal(t, height, f.storedSnapshotHeight(t))
	answer = f.cover(t)
	require.False(t, answer.WorkerRefused)
	require.Equal(t, height, answer.SnapshotHeight)
}

// While the stored snapshot is not due the admission judges by it, and so does the
// query: a link made since is seen by both at the same height.
func TestTheCoverQueryReadsTheStoredSnapshotWhileItIsFresh(t *testing.T) {
	f := newLinkedFixture(t)
	first := uint64(sdk.UnwrapSDKContext(f.ctx).BlockHeight())
	_, result := f.recordResult(t, 0)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, result.RejectCode.String())
	f.link(t, f.verifiers[3])
	dispatchFixtureHeight(f.dispatchFixture, first+types.V1PoolSnapshotIntervalBlocks-1)
	answer := f.cover(t)
	require.False(t, answer.WorkerRefused)
	require.Equal(t, first, answer.SnapshotHeight)
	_, result = f.recordResult(t, 1)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, result.Status, result.RejectCode.String())
	dispatchFixtureHeight(f.dispatchFixture, first+types.V1PoolSnapshotIntervalBlocks)
	require.True(t, f.cover(t).WorkerRefused)
	entry, result := f.recordResult(t, 2)
	f.requireLinkedRefusal(t, entry, result)
}
