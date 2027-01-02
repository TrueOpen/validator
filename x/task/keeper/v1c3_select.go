package keeper

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math"
	"slices"
	"sort"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// ---- sampling ----------------------------------------------------------------

// v1PanelOnSampled records the panel of a task the draw selected. It waits in
// the assignment queue, which the C3 block step drains in the same block, at
// most V1PanelAssignPerBlock per block.
func (k Keeper) v1PanelOnSampled(ctx context.Context, meta types.TaskAuditMetaState) error {
	taskKey := types.NewTaskKey(meta.TaskId)
	params, on, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil || !on {
		return err
	}
	if has, err := k.V1C3.Panel.Has(ctx, taskKey); err != nil || has {
		return err
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return err
	}
	core, err := k.TaskCore.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	// S1: the environment class frozen when the dispatch record was admitted;
	// a later declaration of the Worker does not move the task to another
	// pool. A missing record is an invariant breach (L4): the panel waits in
	// the assignment queue, whose draw fails and retries until C2's life cap
	// closes the audit; it never falls back to an empty class.
	frozen, _, err := k.v1FrozenTaskEnv(ctx, taskKey)
	if err != nil {
		return err
	}
	env := frozen.EnvClassId
	judge, err := k.v1JudgeSnapshot(ctx, core.ModelId)
	if err != nil {
		return err
	}
	if params.Verification.MaterialLockedByWorker() {
		judge.MaterialCheckVersion = types.V1MaterialCheckVersion
	}
	backlog, err := k.v1Backlog(ctx, core.ModelId, env)
	if err != nil {
		return err
	}
	backlog.InflightPanels++
	upload := uint64(0)
	if lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey); err == nil {
		upload = lock.DueHeight
	}
	panel := types.V1PanelAssignmentState{
		TaskId: v1CloneBytes(meta.TaskId), RequiredEnvClassId: env, Worker: meta.Worker, ModelId: v1CloneBytes(core.ModelId),
		Stage: types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_ASSIGNMENT, SampledHeight: height,
		UploadDeadlineHeight: upload, BacklogPauseSeqAtAssign: backlog.PauseSeq, Judge: &judge,
	}
	if err := k.v1SetBacklog(ctx, backlog); err != nil {
		return err
	}
	if !params.Verification.ForceReferenceMajority {
		// The parameters frozen for the task decide, not those current now.
		panel.DrawRule = types.V1PanelDrawRuleRounds
		return k.v1RoundOnSampled(ctx, taskKey, panel, params, height)
	}
	if err := k.V1C3.AssignQueue.Set(ctx, types.NewV1PanelQueueKey(panel)); err != nil {
		return err
	}
	if err := k.v1SavePanel(ctx, panel, 0); err != nil {
		return err
	}
	// Behind a task that waits for seats, this one waits too.
	head, found, err := k.v1QueueNext(ctx, types.NewV1PanelQueueKey(panel).K1(), nil, height)
	if err != nil || !found {
		return err
	}
	first, err := k.V1C3.Panel.Get(ctx, head.K3())
	if errIsNotFound(err) || (err == nil && first.ReferenceRequestedHeight == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	return k.v1PanelWait(ctx, taskKey, panel, params, height)
}

// v1FrozenTaskEnv reads the environment class and Worker addresses frozen on
// a task at dispatch.
func (k Keeper) v1FrozenTaskEnv(ctx context.Context, taskKey types.TaskKey) (types.V1TaskEnvClassState, bool, error) {
	frozen, err := k.V1C3.TaskEnv.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return types.V1TaskEnvClassState{}, false, nil
	}
	return frozen, err == nil, err
}

// v1SavePanel stores the panel and moves its due index from oldDue to the
// panel's next_due_height.
func (k Keeper) v1SavePanel(ctx context.Context, panel types.V1PanelAssignmentState, oldDue uint64) error {
	taskKey := types.NewTaskKey(panel.TaskId)
	if oldDue != 0 && oldDue != panel.NextDueHeight {
		if err := k.V1C3.PanelDue.Remove(ctx, types.NewDeadlineIndexKey(oldDue, taskKey)); err != nil {
			return err
		}
	}
	if panel.NextDueHeight != 0 {
		if err := k.V1C3.PanelDue.Set(ctx, types.NewDeadlineIndexKey(panel.NextDueHeight, taskKey)); err != nil {
			return err
		}
	}
	return k.V1C3.Panel.Set(ctx, taskKey, panel)
}

// ---- candidates ----------------------------------------------------------------

// v1Candidate is one independent Verifier node of a pool snapshot: its
// address set, in-flight cap and whether it had a free slot at the snapshot.
type v1Candidate struct {
	operator  string
	addresses []string
	capacity  uint64
	idle      bool
}

// v1Entity is one independent Verifier entity: the snapshot candidates linked
// by a shared address, identified by SHA-256("TRUEOPEN_V1_ENTITY_V1" || the
// smallest operator address of the entity).
type v1Entity struct {
	id    []byte
	nodes []v1Candidate
}

// v1Pool is what the panel draw sees of one (model, environment class): the
// entities of the pool snapshot that predates the task's draw seed, less the
// Worker's component, and the reference Verifiers covering the pair: all of
// them, and those with a free slot.
type v1Pool struct {
	entities    []v1Entity
	refs        []string
	refsIdle    []string
	refCapacity uint64
}

// v1AssociatedAddresses is an operator's address set A(u): the operator, its
// current service address, its stake owner, revenue recipient and every
// bond funder (§2.2).
func v1AssociatedAddresses(operator, service string, bond hubtypes.ServiceBondState) []string {
	set := []string{operator}
	for _, address := range append([]string{service, bond.StakeOwnerAddress, bond.RevenueRecipientAddress},
		append(append([]string(nil), bond.AuthorizedFunderAddresses...), bond.BondFunderAddresses...)...) {
		if address != "" {
			set = append(set, address)
		}
	}
	sort.Strings(set)
	out := set[:0]
	for i, address := range set {
		if i == 0 || address != set[i-1] {
			out = append(out, address)
		}
	}
	return out
}

// v1VerifierCapacity is a Verifier's in-flight cap.
func v1VerifierCapacity(bond hubtypes.ServiceBondState, exists bool, params types.TaskParamsV1) uint64 {
	if exists && bond.MaxConcurrentVerifications > 0 {
		return uint64(bond.MaxConcurrentVerifications)
	}
	return uint64(params.Verification.DefaultVerifierMaxConcurrent)
}

// v1VerifierEligible checks one independent Verifier of the pool against the
// task's model: a live bond (REGISTERED, as it is from the registration on, or
// ACTIVE) of its own of at least the Hub's minimum, the VERIFIER
// role, neither paused (by itself or after faults) nor suspended, neither jailed nor tombstoned, an
// active service key, the model's verification (or effective audit)
// capability with fresh support, and separation from block production
// (IsConsensusIdentity, always enforced for Verifiers). It returns the
// operator's address set and capacity.
func (k Keeper) v1VerifierEligible(ctx context.Context, hub V1PanelHubKeeper, operator string, modelID []byte,
	minBond uint64, epoch uint64, params types.TaskParamsV1,
) (v1Candidate, bool) {
	bond, exists, err := hub.V1VerifierBond(ctx, operator)
	if err != nil || !exists || !hubtypes.IsLiveServiceBondStatus(bond.Status) ||
		bond.RoleLock != hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER ||
		bond.VerifierPaused || bond.VerifierAutoSuspended || bond.EffectiveActiveBond == 0 || bond.EffectiveActiveBond < minBond {
		return v1Candidate{}, false
	}
	service, ok := k.v1ServiceIdentityClear(ctx, operator)
	if !ok {
		return v1Candidate{}, false
	}
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	raw, err := k.addressCodec.StringToBytes(operator)
	if err != nil {
		return v1Candidate{}, false
	}
	if paused, err := k.faultPaused(ctx, raw, true, uint64(sdkCtx.BlockHeight())); err != nil || paused {
		return v1Candidate{}, false
	}
	address := sdk.AccAddress(raw)
	if k.hubKeeper.GetNodeJailStatus(sdkCtx, address, hubtypes.ServiceBondRoleVerifier) != hubtypes.JailStatusNone ||
		k.hubKeeper.GetNodeTombstone(sdkCtx, address) {
		return v1Candidate{}, false
	}
	capability, ok := k.hubKeeper.GetModelCapability(sdkCtx, address, modelID)
	if !ok || capability.CapabilityVersion == 0 ||
		!(capability.VerificationCapability || (capability.AuditCapability && epoch >= capability.AuditEffectiveFromEpoch)) {
		return v1Candidate{}, false
	}
	support, ok := k.hubKeeper.GetModelSupport(sdkCtx, address, modelID)
	if !ok || !support.DeclaredSupport || support.SupportVersion == 0 || support.SupportFreshUntilEpoch == 0 || epoch >= support.SupportFreshUntilEpoch {
		return v1Candidate{}, false
	}
	inflight, err := k.v1Inflight(ctx, raw)
	if err != nil {
		return v1Candidate{}, false
	}
	capacity := v1VerifierCapacity(bond, true, params)
	return v1Candidate{
		operator: operator, addresses: v1AssociatedAddresses(operator, service, bond),
		capacity: capacity, idle: inflight < capacity,
	}, true
}

// v1ServiceIdentityClear checks that the operator has an active service key
// and that neither the operator, its service address nor its service key
// belongs to a bonded validator (operator account or consensus key); it
// returns the service address. Registered audit vote addresses are not
// consulted (N1): any validator can point its vote address at any account
// without proof of holding it, so counting them would let an outsider drop
// an honest Verifier from the snapshot or the draw.
func (k Keeper) v1ServiceIdentityClear(ctx context.Context, operator string) (string, bool) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	raw, err := k.addressCodec.StringToBytes(operator)
	if err != nil {
		return "", false
	}
	node, ok := k.hubKeeper.GetCortexNode(sdkCtx, sdk.AccAddress(raw))
	if !ok || node.OperatorAddress != operator || node.ServiceKeyStatus != hubtypes.ServiceKeyStatusActive {
		return "", false
	}
	key, err := k.hubKeeper.GetCurrentServiceKey(ctx, shared.ParticipantTypeCortexNode, operator)
	if err != nil {
		return "", false
	}
	var service sdk.AccAddress
	if key.ServiceAddress != "" {
		if service, err = k.addressCodec.StringToBytes(key.ServiceAddress); err != nil {
			return "", false
		}
	}
	pubkey, err := hex.DecodeString(key.ServicePubkey)
	if err != nil {
		return "", false
	}
	overlaps, _, err := k.isBondedConsensusIdentity(ctx, sdk.AccAddress(raw), service, pubkey)
	if err != nil || overlaps {
		return "", false
	}
	return key.ServiceAddress, true
}

// v1WorkerAddresses is the audited Worker's address set.
func (k Keeper) v1WorkerAddresses(ctx context.Context, hub V1PanelHubKeeper, worker string) []string {
	bond, _, _ := hub.V1VerifierBond(ctx, worker)
	service := ""
	if key, err := k.hubKeeper.GetCurrentServiceKey(ctx, shared.ParticipantTypeCortexNode, worker); err == nil {
		service = key.ServiceAddress
	}
	return v1AssociatedAddresses(worker, service, bond)
}

// v1PoolEligibility is what a live eligibility check of the pool needs.
type v1PoolEligibility struct {
	hub     V1PanelHubKeeper
	minBond uint64
	epoch   uint64
}

func (k Keeper) v1PoolEligibilityAt(ctx context.Context, height uint64) (v1PoolEligibility, error) {
	hub, err := k.v1C3Hub()
	if err != nil {
		return v1PoolEligibility{}, err
	}
	hubParams, err := hub.V1HubParams(ctx)
	if err != nil {
		return v1PoolEligibility{}, err
	}
	minBond, err := shared.ParseAmount(hubParams.Service.ServiceBondMinInitial)
	if err != nil {
		return v1PoolEligibility{}, err
	}
	epoch := uint64(0)
	if hubParams.Epoch.EpochLengthBlocks != 0 {
		epoch = height / hubParams.Epoch.EpochLengthBlocks
	}
	return v1PoolEligibility{hub: hub, minBond: minBond, epoch: epoch}, nil
}

// v1PoolSnapshotKey is the key of a pool snapshot.
func v1PoolSnapshotKey(modelID []byte, env string, height uint64) collections.Triple[types.Hash32Key, types.Hash32Key, uint64] {
	return collections.Join3(types.Hash32Key(modelID), types.Hash32Key(types.V1EnvClassHash(env)), height)
}

// v1PoolSnapshotRange covers a pair's pool snapshots up to a height.
func v1PoolSnapshotRange(modelID []byte, env string, to uint64) *collections.Range[collections.Triple[types.Hash32Key, types.Hash32Key, uint64]] {
	return new(collections.Range[collections.Triple[types.Hash32Key, types.Hash32Key, uint64]]).
		StartInclusive(v1PoolSnapshotKey(modelID, env, 0)).EndInclusive(v1PoolSnapshotKey(modelID, env, to))
}

// v1PoolSnapshotLatest is the height of the pair's latest pool snapshot at or below a
// height. It reads one row, however many the pair holds.
func (k Keeper) v1PoolSnapshotLatest(ctx context.Context, modelID []byte, env string, at uint64) (uint64, bool, error) {
	iter, err := k.V1C3.PoolSnapshot.Iterate(ctx, v1PoolSnapshotRange(modelID, env, at).Descending())
	if err != nil {
		return 0, false, err
	}
	defer iter.Close()
	if !iter.Valid() {
		return 0, false, nil
	}
	key, err := iter.Key()
	return key.K3(), err == nil, err
}

// v1PrunePoolSnapshots removes the pair's superseded pool snapshots that no task can
// need any more, oldest first, at most V1PoolSnapshotPrunePerRefresh of them. A task is
// sampled within V1PoolSnapshotRetainBlocks of its anchor. The panel queue holds the
// tasks without seats in the order they were sampled, so the first of them, or height if
// there is none, bounds the anchors that are still to be drawn. This holds for however
// long a task waits: for its material, for free seats or through an outage.
func (k Keeper) v1PrunePoolSnapshots(ctx context.Context, modelID []byte, env string, retain, height uint64) error {
	sampled := height
	pair := types.NewV1PanelQueueKey(types.V1PanelAssignmentState{ModelId: modelID, RequiredEnvClassId: env}).K1()
	if first, found, err := k.v1QueueNext(ctx, pair, nil, height); err != nil {
		return err
	} else if found {
		sampled = first.K2()
	}
	if first, found, err := k.v1UnseatedFirst(ctx, pair); err != nil {
		return err
	} else if found && first.K2() < sampled {
		sampled = first.K2()
	}
	iter, err := k.V1C3.PoolSnapshot.Iterate(ctx, v1PoolSnapshotRange(modelID, env, height))
	if err != nil {
		return err
	}
	var heights []uint64
	for ; iter.Valid() && len(heights) <= types.V1PoolSnapshotPrunePerRefresh; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			_ = iter.Close()
			return err
		}
		heights = append(heights, key.K3())
		if key.K3()+retain > sampled {
			break
		}
	}
	if err := iter.Close(); err != nil {
		return err
	}
	for i := 1; i < len(heights) && heights[i]+retain <= sampled; i++ {
		if err := k.V1C3.PoolSnapshot.Remove(ctx, v1PoolSnapshotKey(modelID, env, heights[i-1])); err != nil {
			return err
		}
	}
	return nil
}

// v1LatestPoolSnapshot is the newest pool snapshot of a pair, found by one seek
// from the end.
func (k Keeper) v1LatestPoolSnapshot(ctx context.Context, modelID []byte, env string) (types.V1PoolSnapshotState, bool, error) {
	iter, err := k.V1C3.PoolSnapshot.Iterate(ctx, collections.NewSuperPrefixedTripleRangeReversed[types.Hash32Key, types.Hash32Key, uint64](
		types.Hash32Key(modelID), types.Hash32Key(types.V1EnvClassHash(env))))
	if err != nil {
		return types.V1PoolSnapshotState{}, false, err
	}
	defer iter.Close()
	if !iter.Valid() {
		return types.V1PoolSnapshotState{}, false, nil
	}
	snapshot, err := iter.Value()
	return snapshot, err == nil, err
}

// v1RefreshPoolSnapshot takes a pool snapshot of (model, environment class)
// when the latest one is V1PoolSnapshotIntervalBlocks old or older (H2). It
// runs at dispatch admission, so every snapshot predates the draw seed of
// the tasks dispatched after it. A snapshot lists every operator of the
// class pool (at most V1MaxVerifiersPerEnvClass) that is an eligible
// independent Verifier of the model now, with its address set, cap and idle
// state. Superseded snapshots that no task can need any more are pruned
// (v1PrunePoolSnapshots).
func (k Keeper) v1RefreshPoolSnapshot(ctx context.Context, modelID []byte, env string, params types.TaskParamsV1, height uint64) error {
	due, err := k.v1PoolSnapshotDue(ctx, modelID, env, height)
	if err != nil || !due {
		return err
	}
	snapshot, err := k.v1PoolSnapshotAt(ctx, modelID, env, params, height)
	if err != nil {
		return err
	}
	if err := k.V1C3.PoolSnapshot.Set(ctx, v1PoolSnapshotKey(modelID, env, height), snapshot); err != nil {
		return err
	}
	return k.v1PrunePoolSnapshots(ctx, modelID, env, params.Verification.V1PoolSnapshotRetainBlocks(), height)
}

// v1PoolSnapshotDue reports whether the admission of a dispatch record at height
// takes a new pool snapshot of the pair: it has none, or its latest one is
// V1PoolSnapshotIntervalBlocks old or older.
func (k Keeper) v1PoolSnapshotDue(ctx context.Context, modelID []byte, env string, height uint64) (bool, error) {
	latest, found, err := k.v1PoolSnapshotLatest(ctx, modelID, env, height)
	if err != nil {
		return false, err
	}
	return !found || height >= latest+types.V1PoolSnapshotIntervalBlocks, nil
}

// v1PoolSnapshotAt is the pool snapshot of the pair as of height. It only reads:
// v1RefreshPoolSnapshot stores it, and Query/V1VerifierCover judges a Worker by it
// when the stored one is due.
func (k Keeper) v1PoolSnapshotAt(ctx context.Context, modelID []byte, env string, params types.TaskParamsV1, height uint64) (types.V1PoolSnapshotState, error) {
	snapshot := types.V1PoolSnapshotState{ModelId: v1CloneBytes(modelID), EnvClassId: env, Height: height}
	check, err := k.v1PoolEligibilityAt(ctx, height)
	if err != nil {
		return snapshot, err
	}
	operators, err := k.v1ClassPool(ctx, env)
	if err != nil {
		return snapshot, err
	}
	for _, operator := range operators {
		if raw, err := k.addressCodec.StringToBytes(operator); err == nil {
			if isRef, _ := k.V1C3.Reference.Has(ctx, raw); isRef {
				continue
			}
		}
		candidate, ok := k.v1VerifierEligible(ctx, check.hub, operator, modelID, check.minBond, check.epoch, params)
		if !ok {
			continue
		}
		snapshot.Entries = append(snapshot.Entries, types.V1PoolSnapshotEntryV1{
			OperatorAddress: operator, Addresses: candidate.addresses, Capacity: candidate.capacity, Idle: candidate.idle,
		})
	}
	return snapshot, nil
}

// v1ClassPool lists the operators of an environment class, at most
// V1MaxVerifiersPerEnvClass.
func (k Keeper) v1ClassPool(ctx context.Context, env string) ([]string, error) {
	iter, err := k.V1C3.EnvPool.Iterate(ctx, collections.NewPrefixedPairRange[types.Hash32Key, types.AddrKey](types.V1EnvClassHash(env)))
	if err != nil {
		return nil, err
	}
	var operators []string
	for ; iter.Valid() && len(operators) < types.V1MaxVerifiersPerEnvClass; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			_ = iter.Close()
			return nil, err
		}
		operator, err := k.v1C3AddrString(key.K2())
		if err != nil {
			continue
		}
		operators = append(operators, operator)
	}
	return operators, iter.Close()
}

// v1PoolSnapshotFor returns the latest pool snapshot of the pair at or below
// anchor, if one is kept.
func (k Keeper) v1PoolSnapshotFor(ctx context.Context, modelID []byte, env string, anchor uint64) (types.V1PoolSnapshotState, bool, error) {
	at, found, err := k.v1PoolSnapshotLatest(ctx, modelID, env, anchor)
	if err != nil || !found {
		return types.V1PoolSnapshotState{}, false, err
	}
	snapshot, err := k.V1C3.PoolSnapshot.Get(ctx, v1PoolSnapshotKey(modelID, env, at))
	return snapshot, err == nil, err
}

// v1BuildPool is the panel pool of a task (H2): the entities of the latest
// pool snapshot of its frozen (model, environment class) at or below the
// task's anchor height, grouped with the Worker's address set frozen at
// dispatch and less the Worker's component (§3.1 第 2 条), and the idle
// reference Verifiers covering the pair. found is false when no snapshot
// predates the anchor.
func (k Keeper) v1BuildPool(ctx context.Context, panel types.V1PanelAssignmentState, anchor uint64, workerAddresses []string,
	params types.TaskParamsV1,
) (pool v1Pool, found bool, err error) {
	hub, err := k.v1C3Hub()
	if err != nil {
		return pool, false, err
	}
	if err := k.v1ReferenceCandidates(ctx, hub, panel, params, &pool); err != nil {
		return pool, false, err
	}
	if panel.RequiredEnvClassId == "" {
		return pool, true, nil
	}
	snapshot, found, err := k.v1PoolSnapshotFor(ctx, panel.ModelId, panel.RequiredEnvClassId, anchor)
	if err != nil || !found {
		return pool, false, err
	}
	candidates := make([]v1Candidate, 0, len(snapshot.Entries))
	for _, entry := range snapshot.Entries {
		if entry.OperatorAddress == panel.Worker {
			continue
		}
		candidates = append(candidates, v1Candidate{operator: entry.OperatorAddress, addresses: entry.Addresses, capacity: entry.Capacity, idle: entry.Idle})
	}
	pool.entities = v1GroupEntities(candidates, workerAddresses)
	return pool, true, nil
}

// v1NodeAlive checks a snapshot candidate at the draw: it was idle at the
// snapshot and is still an eligible independent Verifier of the model with
// a free slot under the smaller of its snapshot and current caps. Becoming
// eligible or idle after the snapshot never adds a candidate (H2); losing
// either only removes one, which the score order makes harmless.
func (k Keeper) v1NodeAlive(ctx context.Context, check v1PoolEligibility, candidate v1Candidate, modelID []byte, params types.TaskParamsV1) bool {
	if !candidate.idle {
		return false
	}
	live, ok := k.v1VerifierEligible(ctx, check.hub, candidate.operator, modelID, check.minBond, check.epoch, params)
	if !ok || !live.idle {
		return false
	}
	if live.capacity > candidate.capacity {
		raw, err := k.addressCodec.StringToBytes(candidate.operator)
		if err != nil {
			return false
		}
		inflight, err := k.v1Inflight(ctx, raw)
		if err != nil || inflight >= candidate.capacity {
			return false
		}
	}
	return true
}

// v1GroupEntities links candidates sharing any address (union-find over the
// candidates and the Worker), drops the Worker's component, and returns the
// remaining entities ordered by entity id. The result depends only on the
// candidates and their addresses.
func v1GroupEntities(candidates []v1Candidate, worker []string) []v1Entity {
	n := len(candidates)
	parent := make([]int, n+1)
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra == rb {
			return
		}
		if ra < rb {
			parent[rb] = ra
		} else {
			parent[ra] = rb
		}
	}
	owner := make(map[string]int, n*4+len(worker))
	link := func(index int, address string) {
		if first, seen := owner[address]; seen {
			union(first, index)
			return
		}
		owner[address] = index
	}
	for _, address := range worker {
		link(n, address)
	}
	for index, candidate := range candidates {
		for _, address := range candidate.addresses {
			link(index, address)
		}
	}
	workerRoot := find(n)
	byRoot := make(map[int]int)
	var entities []v1Entity
	for index, candidate := range candidates {
		root := find(index)
		if root == workerRoot {
			continue
		}
		slot, seen := byRoot[root]
		if !seen {
			slot = len(entities)
			byRoot[root] = slot
			entities = append(entities, v1Entity{})
		}
		entities[slot].nodes = append(entities[slot].nodes, candidate)
	}
	for i := range entities {
		smallest := entities[i].nodes[0].operator
		for _, node := range entities[i].nodes {
			if node.operator < smallest {
				smallest = node.operator
			}
		}
		sum := sha256.Sum256(append([]byte(types.V1EntityIDPrefix), []byte(smallest)...))
		entities[i].id = sum[:]
	}
	sort.Slice(entities, func(i, j int) bool { return bytes.Compare(entities[i].id, entities[j].id) < 0 })
	return entities
}

// v1ReferenceCandidates lists the active reference Verifiers covering the
// panel's (model, environment class), in operator order, which of them are idle, and the
// reference capacity C_ref of the pair. One that v1ReferenceBondRule does not admit
// is left out.
func (k Keeper) v1ReferenceCandidates(ctx context.Context, hub V1PanelHubKeeper, panel types.V1PanelAssignmentState, params types.TaskParamsV1, pool *v1Pool) error {
	refs, err := k.v1CoveringReferences(ctx, panel.ModelId, panel.RequiredEnvClassId)
	if err != nil {
		return err
	}
	rule, err := k.v1PanelReferenceBondRule(ctx, hub, panel, params)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		bond, exists, err := hub.V1VerifierBond(ctx, ref.OperatorAddress)
		if err != nil {
			return err
		}
		if !rule.admits(bond, exists) {
			continue
		}
		capacity := v1VerifierCapacity(bond, exists, params)
		pool.refCapacity += capacity
		if _, ok := k.v1ServiceIdentityClear(ctx, ref.OperatorAddress); !ok {
			continue
		}
		raw, err := k.addressCodec.StringToBytes(ref.OperatorAddress)
		if err != nil {
			continue
		}
		pool.refs = append(pool.refs, ref.OperatorAddress)
		inflight, err := k.v1Inflight(ctx, raw)
		if err != nil {
			return err
		}
		if inflight < capacity {
			pool.refsIdle = append(pool.refsIdle, ref.OperatorAddress)
		}
	}
	return nil
}

// v1CoveringReferences lists the active reference Verifiers that cover a
// (model, environment class), in operator order.
func (k Keeper) v1CoveringReferences(ctx context.Context, modelID []byte, env string) ([]types.ReferenceVerifierState, error) {
	var out []types.ReferenceVerifierState
	if env == "" {
		return nil, nil
	}
	iter, err := k.V1C3.Reference.Iterate(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	for count := 0; iter.Valid() && count < types.V1MaxReferenceVerifiers; iter.Next() {
		count++
		ref, err := iter.Value()
		if err != nil {
			return nil, err
		}
		if v1ReferenceCovers(ref, modelID, env) {
			out = append(out, ref)
		}
	}
	return out, nil
}

func v1ReferenceCovers(ref types.ReferenceVerifierState, modelID []byte, env string) bool {
	if !ref.Active {
		return false
	}
	model, class := false, false
	for _, id := range ref.ModelIds {
		if bytes.Equal(id, modelID) {
			model = true
			break
		}
	}
	for _, id := range ref.EnvClassIds {
		if id == env {
			class = true
			break
		}
	}
	return model && class
}

// ---- the draw ------------------------------------------------------------------

// v1Score is SHA-256(prefix || seed || extra...) read as a 32-byte big-endian
// number: an entity is ranked by v1Score(TRUEOPEN_V1_ENTITY_DRAW_V1, seed,
// entity_id), a node of an entity by v1Score(TRUEOPEN_V1_ENTITY_NODE_V1,
// seed, entity_id, operator). The independent seats go to the entities of
// lowest score that have a live node, and to that entity's live node of
// lowest score (H2). A candidate's score does not depend on who else is in
// the pool, so a Verifier that leaves the pool or stops being idle after the
// seed is known cannot change who else is drawn; the only way into a panel is
// to be in the snapshot that predates the seed.
func v1Score(prefix string, seed []byte, extra ...[]byte) []byte {
	input := append([]byte(prefix), seed...)
	for _, part := range extra {
		input = append(input, part...)
	}
	sum := sha256.Sum256(input)
	return sum[:]
}

// v1RankEntities orders entities by their draw score (ties by entity id).
func v1RankEntities(entities []v1Entity, seed []byte) []v1Entity {
	type ranked struct {
		score  []byte
		entity v1Entity
	}
	rows := make([]ranked, len(entities))
	for i, entity := range entities {
		rows[i] = ranked{score: v1Score(types.V1EntityDrawPrefix, seed, entity.id), entity: entity}
	}
	sort.Slice(rows, func(i, j int) bool {
		if c := bytes.Compare(rows[i].score, rows[j].score); c != 0 {
			return c < 0
		}
		return bytes.Compare(rows[i].entity.id, rows[j].entity.id) < 0
	})
	out := make([]v1Entity, len(rows))
	for i, row := range rows {
		out[i] = row.entity
	}
	return out
}

// v1PickNode returns the live node of lowest score of an entity, or "".
func v1PickNode(entity v1Entity, seed []byte, alive func(v1Candidate) bool) string {
	best, bestScore := "", []byte(nil)
	for _, node := range entity.nodes {
		score := v1Score(types.V1EntityNodePrefix, seed, entity.id, []byte(node.operator))
		if bestScore != nil && bytes.Compare(score, bestScore) >= 0 {
			continue
		}
		if alive(node) {
			best, bestScore = node.operator, score
		}
	}
	return best
}

// v1PickEntities walks the ranked entities and returns the first count live
// nodes, one per entity; all walks the whole ranking (the share gate of
// case A needs every live entity).
func v1PickEntities(ranked []v1Entity, seed []byte, count int, all bool, alive func(v1Candidate) bool) (picked []string, live int) {
	for _, entity := range ranked {
		if !all && len(picked) >= count {
			break
		}
		node := v1PickNode(entity, seed, alive)
		if node == "" {
			continue
		}
		live++
		if len(picked) < count {
			picked = append(picked, node)
		}
	}
	return picked, live
}

// v1Draw is the reference Verifier draw from the task's draw seed. Every
// value is SHA-256(prefix || seed || extra || uint32_be(step)) read as
// BigEndian uint64 of its first 8 bytes, accepted below the largest multiple
// of n (rejection sampling); step counts every hash of one prefix. After
// v1DrawMaxTries rejections the last value is taken modulo n (bias below
// 2^-58 per draw), so the loop is bounded. Reference Verifiers are appointed
// by governance; their idle state is read at the draw.
type v1Draw struct {
	seed  []byte
	steps map[string]uint32
}

const v1DrawMaxTries = 64

func newV1Draw(seed []byte) *v1Draw { return &v1Draw{seed: seed, steps: map[string]uint32{}} }

func (d *v1Draw) index(prefix string, extra []byte, n int) int {
	if n <= 1 {
		return 0
	}
	limit := (math.MaxUint64 / uint64(n)) * uint64(n)
	var value uint64
	for try := 0; try < v1DrawMaxTries; try++ {
		step := d.steps[prefix]
		d.steps[prefix] = step + 1
		var counter [4]byte
		binary.BigEndian.PutUint32(counter[:], step)
		input := append(append(append([]byte(prefix), d.seed...), extra...), counter[:]...)
		sum := sha256.Sum256(input)
		value = binary.BigEndian.Uint64(sum[:8])
		if value < limit {
			break
		}
	}
	return int(value % uint64(n))
}

// pickRefs draws count distinct reference Verifiers uniformly.
func (d *v1Draw) pickRefs(refs []string, count int) []string {
	remaining := append([]string(nil), refs...)
	var out []string
	for len(out) < count && len(remaining) > 0 {
		i := d.index(types.V1ReferenceDrawPrefix, nil, len(remaining))
		out = append(out, remaining[i])
		remaining = append(remaining[:i], remaining[i+1:]...)
	}
	return out
}

// v1PanelPlan is the outcome of a panel draw.
type v1PanelPlan struct {
	primaries  []string
	primaryRef []bool
	backupRef  string
	// backups are the other substitutes, in the order they are woken.
	backups     []string
	refMajority bool
	// noPanel: case C, the task waits for free seats.
	noPanel bool
}

// v1PlanPanel applies §3.1 第 3 条 to the entities of the pool. alive reports
// a snapshot candidate that is an eligible Verifier with a free slot at the
// draw, eligible one that is an eligible Verifier, free or not. An entity is
// eligible (M_eligible) if one of its nodes is, and free (M_avail) if one of
// them is alive.
//
//	A: only with force_reference_majority off: M_eligible >=
//	   min_independent_verifiers_pure, M_avail >= 3 and M_avail * 10000 >=
//	   M_eligible * min_avail_entity_share_bps_pure -> 3 primaries, the first
//	   free entities of the ranking, and backup_verifier_count substitutes,
//	   the next eligible ones, one node per entity. A substitute need not be
//	   free: it is woken only if a seat falls empty, and is passed over if it
//	   is full then;
//	B: otherwise, with M_avail >= 1 and two idle references -> 2 references
//	   and 1 independent, a reference and an independent substitute; with
//	   M_avail == 0 and three idle references -> 3 references. References make
//	   up the substitutes to backup_verifier_count;
//	C: otherwise no panel yet.
//
// A reference substitute need not be idle: it is woken only if a seat falls
// empty, and a full reference group must not cost the panel its substitutes.
//
// With force_reference_majority on (the recommended value) only the first two
// live entities of the ranking are checked.
func v1PlanPanel(pool v1Pool, params types.TaskParamsV1, seed []byte, alive, eligible func(v1Candidate) bool) v1PanelPlan {
	v := params.Verification
	ranked := v1RankEntities(pool.entities, seed)
	if !v.ForceReferenceMajority {
		if plan, ok := v1PlanPurePanel(ranked, params, seed, alive, eligible); ok {
			return plan
		}
	}
	independents, _ := v1PickEntities(ranked, seed, 2, false, alive)
	draw := newV1Draw(seed)
	plan := v1PanelPlan{refMajority: true}
	switch {
	case len(independents) >= 1 && len(pool.refsIdle) >= 2:
		refs := draw.pickRefs(pool.refsIdle, 2)
		plan.primaries = []string{refs[0], refs[1], independents[0]}
		plan.primaryRef = []bool{true, true, false}
	case len(independents) == 0 && len(pool.refsIdle) >= types.V1PanelPrimarySeats:
		plan.primaries, plan.primaryRef = draw.pickRefs(pool.refsIdle, types.V1PanelPrimarySeats), []bool{true, true, true}
	default:
		return v1PanelPlan{noPanel: true}
	}
	standing := draw.pickRefs(v1Without(pool.refs, plan.primaries), int(v.BackupVerifierCount))
	if len(standing) > 0 {
		plan.backupRef, standing = standing[0], standing[1:]
	}
	if len(independents) > 1 {
		plan.backups = []string{independents[1]}
	}
	for _, ref := range standing {
		if len(plan.backups)+1 < int(v.BackupVerifierCount) {
			plan.backups = append(plan.backups, ref)
		}
	}
	return plan
}

// v1PlanPurePanel is case A of v1PlanPanel over the ranked entities.
func v1PlanPurePanel(ranked []v1Entity, params types.TaskParamsV1, seed []byte, alive, eligible func(v1Candidate) bool) (v1PanelPlan, bool) {
	v := params.Verification
	plan := v1PanelPlan{primaryRef: []bool{false, false, false}}
	// The entities that hold no seat, in the order of the ranking, each with
	// the node that would stand in for it.
	var standing []string
	qualified, free := 0, 0
	for _, entity := range ranked {
		seat := v1PickNode(entity, seed, alive)
		if seat != "" {
			free++
			qualified++
			if len(plan.primaries) < types.V1PanelPrimarySeats {
				plan.primaries = append(plan.primaries, seat)
				continue
			}
			standing = append(standing, seat)
			continue
		}
		if substitute := v1PickNode(entity, seed, eligible); substitute != "" {
			qualified++
			standing = append(standing, substitute)
		}
	}
	if uint64(qualified) < uint64(v.MinIndependentVerifiersPure) || free < types.V1PanelPrimarySeats ||
		uint64(free)*uint64(types.BasisPointsMaximum) < uint64(qualified)*uint64(v.MinAvailEntityShareBpsPure) {
		return v1PanelPlan{}, false
	}
	if len(standing) > int(v.BackupVerifierCount) {
		standing = standing[:v.BackupVerifierCount]
	}
	plan.backups = standing
	return plan, true
}

// v1Without returns the operators that are not among drawn, in order.
func v1Without(operators, drawn []string) []string {
	var out []string
	for _, operator := range operators {
		if !slices.Contains(drawn, operator) {
			out = append(out, operator)
		}
	}
	return out
}

// v1PanelAssign draws the panel of a queued task, or leaves it in the queue while
// too few seats are free (v1PanelWait).
func (k Keeper) v1PanelAssign(ctx context.Context, taskKey types.TaskKey, height uint64) error {
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	queued := types.NewV1PanelQueueKey(panel)
	if panel.Stage != types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_ASSIGNMENT {
		return k.V1C3.AssignQueue.Remove(ctx, queued)
	}
	params, _, err := k.v1C3TaskParams(ctx, taskKey)
	if err != nil {
		return err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return errorsmod.Wrap(types.ErrInvariantBroken, "V1 panel without an audit record")
	}
	frozen, hasFrozen, err := k.v1FrozenTaskEnv(ctx, taskKey)
	if err != nil {
		return err
	}
	if !hasFrozen {
		return errorsmod.Wrap(types.ErrInvariantBroken, "V1 panel without the environment class frozen at dispatch")
	}
	// Without a pool snapshot that predates the seed no independent Verifier is
	// a candidate. A task drawn without a beacon has a seed like any other.
	pool, _, err := k.v1BuildPool(ctx, panel, meta.AnchorHeight, frozen.WorkerAddresses, params)
	if err != nil {
		return err
	}
	check, err := k.v1PoolEligibilityAt(ctx, height)
	if err != nil {
		return err
	}
	alive := func(candidate v1Candidate) bool { return k.v1NodeAlive(ctx, check, candidate, panel.ModelId, params) }
	eligible := func(candidate v1Candidate) bool {
		_, ok := k.v1VerifierEligible(ctx, check.hub, candidate.operator, panel.ModelId, check.minBond, check.epoch, params)
		return ok
	}
	plan := v1PlanPanel(pool, params, meta.DrawSeed, alive, eligible)
	if plan.noPanel {
		return k.v1PanelWait(ctx, taskKey, panel, params, height)
	}
	if err := k.V1C3.AssignQueue.Remove(ctx, queued); err != nil {
		return err
	}
	oldDue := panel.NextDueHeight
	if err := k.v1PanelWaitOver(ctx, &panel, params, height); err != nil {
		return err
	}
	return k.v1SeatPanel(ctx, taskKey, panel, plan, params, height, oldDue, 0)
}

// v1SeatPanel gives a task the panel of a plan: it opens the seats, binds the
// substitutes and, when the material is locked already, opens the verify
// window or the wait for the step seed. oldDue is the panel's due height
// before the draw; roundAnchor is the anchor of the draw round, 0 for a panel
// drawn in the block that sampled its task.
func (k Keeper) v1SeatPanel(ctx context.Context, taskKey types.TaskKey, panel types.V1PanelAssignmentState, plan v1PanelPlan,
	params types.TaskParamsV1, height, oldDue, roundAnchor uint64,
) error {
	panel.PrimaryVerifiers, panel.PrimaryIsReference = plan.primaries, plan.primaryRef
	panel.SeatOccupants = append([]string(nil), plan.primaries...)
	panel.SeatIsReference = append([]bool(nil), plan.primaryRef...)
	panel.BackupReferenceVerifier, panel.BackupIndependentVerifiers = plan.backupRef, plan.backups
	panel.BackupIndActivated = make([]bool, len(plan.backups))
	panel.IsReferenceMajority = plan.refMajority
	panel.Stage = types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_MATERIAL
	for seat, operator := range plan.primaries {
		if err := k.v1OpenSeat(ctx, panel.TaskId, operator, uint32(seat), plan.primaryRef[seat], false); err != nil {
			return err
		}
	}
	// A substitute is bound to the panel from the draw on: while it may be
	// woken it holds the task as an open obligation (no role switch, no
	// unbonding) (CHAINFIX1, package C audit 15; v1SyncSubstituteIndex).
	if err := k.v1SyncSubstituteIndex(ctx, panel); err != nil {
		return err
	}
	if err := emitTypedEvent(ctx, &types.EventV1PanelAssigned{TaskId: v1CloneBytes(panel.TaskId), Worker: panel.Worker,
		EnvClassId: panel.RequiredEnvClassId, PrimaryVerifiers: append([]string(nil), plan.primaries...),
		IsReferenceMajority: plan.refMajority, DrawCount: panel.DrawCount, RoundAnchorHeight: roundAnchor}); err != nil {
		return err
	}
	if lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey); err == nil && lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_LOCKED {
		// The material was locked while the panel waited in the queue.
		verifyDeadline, overflow := checkedHeightAdd(height, params.Verification.VerifyWindowBlocks)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "verify window overflows")
		}
		panel.MaterialLockedHeight = height
		if panel.DrawRule == types.V1PanelDrawRuleRounds && lock.LockedHeight != 0 {
			panel.MaterialLockedHeight = lock.LockedHeight
		}
		v1AnchorStepSeed(&panel, height)
		if v1StepSeedPending(panel) {
			// The commit window opens with the step seed (v1PanelSeedDue).
			panel.NextDueHeight = v1StepSeedPollHeight(panel, height)
		} else if err := k.v1PanelStartVerify(ctx, &panel, params, height, verifyDeadline); err != nil {
			return err
		}
	}
	return k.v1SavePanel(ctx, panel, oldDue)
}

// v1PanelWait keeps a task in the assignment queue until enough seats are free:
// at most reference_window_blocks from the lock of its material, after which it
// ends unverified (v1PanelDue). Before the lock the task has no deadline of its
// own, the material windows run. It keeps its place in the queue, so that seats
// go to the task that waited longest, and counts in the backlog of its pair.
//
// The wait is kept in the fields of the reference stage, which no panel enters any
// more: reference_requested_height is the height it began and
// reference_arb_deadline_height its deadline.
func (k Keeper) v1PanelWait(ctx context.Context, taskKey types.TaskKey, panel types.V1PanelAssignmentState, params types.TaskParamsV1, height uint64) error {
	began := panel.ReferenceRequestedHeight == 0
	if began {
		panel.ReferenceRequestedHeight = height
		if err := k.v1BacklogReferenceEnter(ctx, panel.ModelId, panel.RequiredEnvClassId, params, height); err != nil {
			return err
		}
	}
	if panel.ReferenceArbDeadlineHeight != 0 {
		return nil
	}
	lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if err == nil && lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_LOCKED {
		deadline, overflow := checkedHeightAdd(height, params.Verification.ReferenceWindowBlocks)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "the wait for seats overflows")
		}
		panel.ReferenceArbDeadlineHeight, panel.NextDueHeight = deadline, deadline
	} else if !began {
		return nil
	}
	return k.v1SavePanel(ctx, panel, 0)
}

// v1PanelWaitOver takes a task that got its seats out of the backlog. A pause that
// began while it waited does not excuse the seats drawn now.
func (k Keeper) v1PanelWaitOver(ctx context.Context, panel *types.V1PanelAssignmentState, params types.TaskParamsV1, height uint64) error {
	if panel.ReferenceRequestedHeight == 0 {
		return nil
	}
	backlog, err := k.v1Backlog(ctx, panel.ModelId, panel.RequiredEnvClassId)
	if err != nil {
		return err
	}
	if err := k.v1BacklogReferenceLeave(ctx, &backlog, true, params, height); err != nil {
		return err
	}
	panel.ReferenceRequestedHeight, panel.ReferenceArbDeadlineHeight, panel.NextDueHeight = 0, 0, 0
	panel.BacklogPauseSeqAtAssign = backlog.PauseSeq
	return k.v1SetBacklog(ctx, backlog)
}

// v1PanelSubstitutes lists the panel's substitutes not yet woken or passed
// over: the reference substitute, then the independent ones in draw order.
func v1PanelSubstitutes(panel types.V1PanelAssignmentState) []string {
	var out []string
	if panel.BackupReferenceVerifier != "" && !panel.BackupRefActivated {
		out = append(out, panel.BackupReferenceVerifier)
	}
	for i, backup := range panel.BackupIndependentVerifiers {
		if i < len(panel.BackupIndActivated) && !panel.BackupIndActivated[i] {
			out = append(out, backup)
		}
	}
	return out
}

// v1SubstitutesWakeable reports whether the panel may still wake a
// substitute: it waits for its material or verifies it. Reveals that end without
// a majority wake one too (v1PanelNoMajority).
func v1SubstitutesWakeable(panel types.V1PanelAssignmentState) bool {
	return panel.Stage == types.V1PanelStageV1_V1_PANEL_STAGE_V1_AWAITING_MATERIAL ||
		panel.Stage == types.V1PanelStageV1_V1_PANEL_STAGE_V1_VERIFYING
}

// v1SyncSubstituteIndex keeps the standing substitutes' obligations in step
// with the panel (CHAINFIX1, round 1 L2): listed in VerifierTaskIdx while the
// panel may wake them, released with the panel. The genesis import rebuilds the
// index the same way.
func (k Keeper) v1SyncSubstituteIndex(ctx context.Context, panel types.V1PanelAssignmentState) error {
	wakeable := v1SubstitutesWakeable(panel)
	for _, substitute := range v1PanelSubstitutes(panel) {
		var err error
		if wakeable {
			err = k.v1IndexPanelMember(ctx, panel.TaskId, substitute)
		} else {
			err = k.v1UnindexSubstitute(ctx, panel.TaskId, substitute)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// v1IndexPanelMember lists the task among the operator's open panel
// obligations (VerifierTaskIdx), seat or standing substitute.
func (k Keeper) v1IndexPanelMember(ctx context.Context, taskID []byte, operator string) error {
	raw, err := k.v1C3AddrKey("verifier", operator)
	if err != nil {
		return err
	}
	return k.V1C3.VerifierTaskIdx.Set(ctx, collections.Join(raw, types.Hash32Key(taskID)))
}

// v1UnindexSubstitute drops a substitute that will not sit on the panel from
// the operator's obligations, unless it holds a seat of the task.
func (k Keeper) v1UnindexSubstitute(ctx context.Context, taskID []byte, operator string) error {
	if _, seated, err := k.v1GetVote(ctx, taskID, operator); err != nil || seated {
		return err
	}
	raw, err := k.v1C3AddrKey("verifier", operator)
	if err != nil {
		return err
	}
	return k.V1C3.VerifierTaskIdx.Remove(ctx, collections.Join(raw, types.Hash32Key(taskID)))
}

// v1OpenSeat writes a seat and takes one of the Verifier's in-flight slots.
func (k Keeper) v1OpenSeat(ctx context.Context, taskID []byte, operator string, seat uint32, isReference, isBackup bool) error {
	raw, err := k.v1C3AddrKey("verifier", operator)
	if err != nil {
		return err
	}
	vote := types.V1PanelVoteState{
		TaskId: v1CloneBytes(taskID), Verifier: operator, SeatIndex: seat, IsReference: isReference, IsBackup: isBackup,
		HoldsInflight: true,
	}
	if err := k.V1C3.Vote.Set(ctx, collections.Join(types.Hash32Key(taskID), raw), vote); err != nil {
		return err
	}
	if err := k.V1C3.VerifierTaskIdx.Set(ctx, collections.Join(raw, types.Hash32Key(taskID))); err != nil {
		return err
	}
	return k.v1AddInflight(ctx, raw, 1)
}

// v1Inflight reads a Verifier's in-flight count.
func (k Keeper) v1Inflight(ctx context.Context, raw types.AddrKey) (uint64, error) {
	count, err := k.V1C3.Inflight.Get(ctx, raw)
	if errIsNotFound(err) {
		return 0, nil
	}
	return count, err
}

// v1AddInflight adds delta (+1 or -1) to a Verifier's in-flight count; a
// count of zero deletes the key.
func (k Keeper) v1AddInflight(ctx context.Context, raw types.AddrKey, delta int) error {
	count, err := k.v1Inflight(ctx, raw)
	if err != nil {
		return err
	}
	switch {
	case delta > 0:
		count++
	case count > 0:
		count--
	default:
		return errorsmod.Wrap(types.ErrInvariantBroken, "Verifier in-flight count underflows")
	}
	if count == 0 {
		return k.V1C3.Inflight.Remove(ctx, raw)
	}
	return k.V1C3.Inflight.Set(ctx, raw, count)
}
