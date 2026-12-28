package keeper

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"strconv"
	"testing"
	"time"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/codec"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/runtime"
	"github.com/cosmos/cosmos-sdk/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	gateDay       = uint64(20_000)
	gateMinStake  = uint64(100)
	gateSegBytes  = 4
	gateOutcomeOK = types.ModelDayOutcome_MODEL_DAY_OUTCOME_COUNTED
	gateCapped    = types.ModelDayOutcome_MODEL_DAY_OUTCOME_CAPPED
	gateLowStake  = types.ModelDayOutcome_MODEL_DAY_OUTCOME_LOW_STAKE
	gateFew       = types.ModelDayOutcome_MODEL_DAY_OUTCOME_FEW_ENTITIES
)

// gateNode is one member of the fake pool.
type gateNode struct {
	bond    uint64
	models  []byte
	service string
	funders []string
	// foreign holds addresses the node names without the owner's consent.
	foreign []string
	mutate  func(*hubtypes.CandidateWeightInputsV1)
}

type gateHost struct {
	*fakeHost
	snapshotID []byte
	stakeless  bool
	scoreFloor uint32
	nodes      map[uint32]gateNode
	broken     map[uint32]bool
	reads      int
}

func nodeName(slot uint32) string { return fmt.Sprintf("operator-%d", slot) }

func (h *gateHost) GetCurrentCandidatePool(sdk.Context) (hubtypes.CandidatePoolSnapshotState, bool) {
	rule := hubtypes.WeightRuleVersionV1
	if h.stakeless {
		rule = hubtypes.WeightRuleVersionV2
	}
	return hubtypes.CandidatePoolSnapshotState{
		SnapshotId: h.snapshotID, ActiveCount: uint32(len(h.nodes)), PublishedHeight: 1,
		Status:               hubtypes.CandidatePoolSnapshotStatus_CANDIDATE_POOL_SNAPSHOT_STATUS_ACTIVE,
		WorkerStakeWeightPpm: 500_000, WorkerPerformanceWeightPpm: 500_000,
		WeightRuleVersion: rule, StakelessAdmission: h.stakeless, ScoreFloorPpm: h.scoreFloor,
	}, len(h.snapshotID) != 0
}

func (h *gateHost) GetCandidatePoolLayout(context.Context, []byte) (uint32, uint32, uint32, bool) {
	highest := uint32(0)
	for slot := range h.nodes {
		highest = max(highest, slot)
	}
	segments := highest/(gateSegBytes*8) + 1
	return segments * gateSegBytes * 8, gateSegBytes, segments, true
}

func (h *gateHost) CandidatePoolSegmentBitmap(_ context.Context, _ []byte, segment uint32) ([]byte, error) {
	bitmap := make([]byte, gateSegBytes)
	for slot := range h.nodes {
		if slot/(gateSegBytes*8) == segment {
			bit := slot % (gateSegBytes * 8)
			bitmap[bit/8] |= 1 << (bit % 8)
		}
	}
	return bitmap, nil
}

func (h *gateHost) ResolveCandidatePoolMember(_ context.Context, _ []byte, slot uint32) (hubtypes.CandidatePoolMemberState, hubtypes.CandidateSlotBindingState, error) {
	h.reads++
	node, ok := h.nodes[slot]
	if !ok || h.broken[slot] {
		return hubtypes.CandidatePoolMemberState{}, hubtypes.CandidateSlotBindingState{}, errors.New("no member")
	}
	inputs := &hubtypes.CandidateWeightInputsV1{
		ActiveBond: shared.NewAmount(node.bond), AvailableBond: shared.NewAmount(node.bond),
		PerformanceScorePpm: 1_000_000, PerformanceMethodVersion: 1, CandidateJailFactorPpm: 1_000_000,
		WorkerPenaltyFactorPpm: 1_000_000, VerifierPenaltyFactorPpm: 1_000_000, InferenceCapable: true, Staked: node.bond > 0,
	}
	for _, model := range node.models {
		inputs.Profiles = append(inputs.Profiles, &hubtypes.CandidateProfileWeightInputV1{
			ModelId: gateModelID(model), ProfileVersion: 1, ProfileSupportFresh: true, InferenceCapable: true,
			MinStakeSnapshot: shared.NewAmount(gateMinStake), WorkerPerformancePpm: 1_000_000,
		})
	}
	if node.mutate != nil {
		node.mutate(inputs)
	}
	return hubtypes.CandidatePoolMemberState{Slot: slot, OperatorAddress: nodeName(slot), WeightInputs: inputs}, hubtypes.CandidateSlotBindingState{}, nil
}

func (h *gateHost) CommittedServiceBond(ctx context.Context, operator string) (uint64, error) {
	bond, err := h.GetServiceBondState(ctx, operator)
	return bond.ActiveBond, err
}

func (h *gateHost) GetServiceBondState(_ context.Context, operator string) (hubtypes.ServiceBondState, error) {
	for slot, node := range h.nodes {
		if nodeName(slot) == operator {
			state := hubtypes.ServiceBondState{OperatorAddress: operator, BondFunderAddresses: node.funders, AuthorizedFunderAddresses: node.foreign}
			if len(node.foreign) > 1 {
				state.StakeOwnerAddress, state.RevenueRecipientAddress = node.foreign[0], node.foreign[1]
			}
			return state, nil
		}
	}
	return hubtypes.ServiceBondState{}, errors.New("no bond")
}

func (h *gateHost) GetCurrentServiceKey(_ context.Context, _, operator string) (hubtypes.CurrentServiceKeySnapshot, error) {
	for slot, node := range h.nodes {
		if nodeName(slot) == operator && node.service != "" {
			return hubtypes.CurrentServiceKeySnapshot{ServiceAddress: node.service}, nil
		}
	}
	return hubtypes.CurrentServiceKeySnapshot{}, errors.New("no key")
}

func gateModelID(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func gateEntry(model byte, stake uint64, entities, multiplier uint32) types.WhitelistEntry {
	return types.WhitelistEntry{
		ModelId: gateModelID(model), ProfileVersion: 1, StandardSpecHash: gateModelID(0xee),
		MinPoolStake: shared.NewAmount(stake), MinEntities: entities, CapMultiplierBps: multiplier,
		Status: types.WhitelistStatus_WHITELIST_STATUS_ACTIVE, ReferenceUnitPrice: shared.NewAmount(1_000_000), ReferenceQuantity: 1_000_000,
	}
}

func gateGenesis(entries ...types.WhitelistEntry) *types.GenesisState {
	gs := types.DefaultGenesis()
	gs.Bucket.GenesisDay, gs.Bucket.Day = gateDay, gateDay-1
	gs.Bucket.SupplySideStandard = shared.NewAmount(1_000)
	gs.Whitelist = entries
	return gs
}

func atDay(ctx sdk.Context, day uint64, seconds int64) sdk.Context {
	return ctx.WithBlockTime(time.Unix(int64(day)*86_400+seconds, 0).UTC())
}

func newGateFixture(t *testing.T, gs *types.GenesisState) (Keeper, sdk.Context, *gateHost) {
	t.Helper()
	key := storetypes.NewKVStoreKey(types.StoreKey)
	ctx := testutil.DefaultContextWithDB(t, key, storetypes.NewTransientStoreKey("t")).Ctx
	host := &gateHost{
		fakeHost: &fakeHost{enabled: true, moved: map[string]uint64{}}, snapshotID: gateModelID(0xa0), scoreFloor: 100_000,
		nodes: map[uint32]gateNode{}, broken: map[uint32]bool{},
	}
	k := NewKeeper(runtime.NewKVStoreService(key), codec.NewProtoCodec(codectypes.NewInterfaceRegistry()),
		addresscodec.NewBech32Codec("trueopen"), address.Module("gov")[:20], host, host, host, nil)
	require.NoError(t, k.InitGenesis(ctx, *gs))
	return k, atDay(ctx, gateDay, 0).WithBlockHeight(10), host
}

// snapshot replaces the pool, as a new epoch does.
func (h *gateHost) snapshot(id byte, nodes map[uint32]gateNode) {
	h.snapshotID, h.nodes = gateModelID(id), nodes
}

// finishGateDay ends the day the readings of the test belong to.
func finishGateDay(t *testing.T, k Keeper, ctx sdk.Context) {
	t.Helper()
	require.NoError(t, k.finishModelGateDays(ctx, gateDay+1))
}

// gateFailures lists the steps that failed since the context was made.
func gateFailures(ctx sdk.Context) (steps []string) {
	for _, event := range ctx.EventManager().Events() {
		if event.Type == types.EventTypeModelGateFailed {
			steps = append(steps, event.Attributes[0].Value)
		}
	}
	return steps
}

func gateEvents(ctx sdk.Context, kind string) (found []map[string]string) {
	for _, event := range ctx.EventManager().Events() {
		if event.Type == kind {
			attributes := map[string]string{}
			for _, attribute := range event.Attributes {
				attributes[attribute.Key] = attribute.Value
			}
			found = append(found, attributes)
		}
	}
	return found
}

func requireGate(t *testing.T, k Keeper, ctx sdk.Context, day uint64, model byte, flow, wantCounted, wantCap uint64, want types.ModelDayOutcome) {
	t.Helper()
	counted, limit, outcome, err := k.gateModel(ctx, day, modelKey(gateModelID(model), 1), flow)
	require.NoError(t, err)
	require.Equal(t, want, outcome)
	require.Equal(t, wantCounted, counted)
	require.Equal(t, wantCap, limit)
}

func threeNodes(bond uint64, models ...byte) map[uint32]gateNode {
	return map[uint32]gateNode{
		0: {bond: bond, models: models}, 1: {bond: bond, models: models}, 40: {bond: bond, models: models},
	}
}

func TestStakeAddedBeforeTheCloseDoesNotPassTheGate(t *testing.T) {
	for name, tc := range map[string]struct {
		early map[uint32]gateNode
		want  types.ModelDayOutcome
	}{
		"stake":    {map[uint32]gateNode{0: {bond: 100, models: []byte{1}}, 1: {bond: 100, models: []byte{1}}, 2: {bond: 100, models: []byte{1}}}, gateLowStake},
		"entities": {map[uint32]gateNode{0: {bond: 300, models: []byte{1}}, 1: {bond: 300, models: []byte{1}}}, gateFew},
	} {
		t.Run(name, func(t *testing.T) {
			k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 600, 3, 10_000)))
			host.snapshot(1, tc.early)
			require.NoError(t, k.sampleModelGates(ctx))
			// The last snapshot of the day, and the one the day closes under, pass.
			host.snapshot(2, threeNodes(300, 1))
			require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay, 86_399)))
			next := atDay(ctx, gateDay+1, 0)
			require.NoError(t, k.sampleModelGates(next))
			requireGate(t, k, next, gateDay, 1, 50, 0, 1_000, tc.want)

			// The day after counts, because it saw only the full pool.
			bucket, err := k.Bucket.Get(next)
			require.NoError(t, err)
			bucket.Day = gateDay
			require.NoError(t, k.Bucket.Set(next, bucket))
			_, _, _, err = k.gateModel(next, gateDay+1, modelKey(gateModelID(1), 1), 50)
			require.ErrorContains(t, err, "not finished")
			after := atDay(ctx, gateDay+2, 0)
			require.NoError(t, k.sampleModelGates(after))
			requireGate(t, k, after, gateDay+1, 1, 50, 50, 1_000, gateOutcomeOK)
		})
	}
}

// A pool that is short for less than a tenth of the day does not decide it, a
// longer one does, and a day counts once the pool held for more than nine tenths.
func TestTheDayClosesWithItsLowPercentile(t *testing.T) {
	short := map[uint32]gateNode{0: {bond: 300, models: []byte{1}}}
	type change struct {
		second int64
		nodes  map[uint32]gateNode
	}
	full := threeNodes(300, 1)
	for name, tc := range map[string]struct {
		changes []change
		want    types.ModelDayOutcome
	}{
		"steady":                       {[]change{{0, full}}, gateOutcomeOK},
		"a short pool after a restart": {[]change{{0, short}, {900, full}}, gateOutcomeOK},
		"a dip at noon":                {[]change{{0, full}, {43_200, short}, {51_800, full}}, gateOutcomeOK},
		"a tenth of the day":           {[]change{{0, full}, {43_200, short}, {51_840, full}}, gateLowStake},
		"several dips add up":          {[]change{{0, full}, {10_000, short}, {15_000, full}, {30_000, short}, {35_000, full}}, gateLowStake},
		"full for the last hours only": {[]change{{0, short}, {8_700, full}}, gateLowStake},
		"full at the close only":       {[]change{{0, short}, {86_000, full}}, gateLowStake},
	} {
		t.Run(name, func(t *testing.T) {
			k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 600, 3, 10_000)))
			for i, change := range tc.changes {
				host.snapshot(byte(i+1), change.nodes)
				require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay, change.second)))
			}
			require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay, 86_399)))
			next := atDay(ctx, gateDay+1, 0)
			require.NoError(t, k.sampleModelGates(next))
			counted := uint64(0)
			if tc.want == gateOutcomeOK {
				counted = 50
			}
			requireGate(t, k, next, gateDay, 1, 50, counted, 1_000, tc.want)
			require.Empty(t, gateFailures(ctx))
			require.Empty(t, gateEvents(ctx, types.EventTypeModelGateSampleReused))
		})
	}
}

func TestLowPercentile(t *testing.T) {
	values := func(pairs ...uint64) (list []timedValue) {
		for i := 0; i < len(pairs); i += 2 {
			list = append(list, timedValue{pairs[i], pairs[i+1]})
		}
		return list
	}
	require.Equal(t, uint64(7), lowPercentile(values(7, 1), 1_000))
	require.Equal(t, uint64(9), lowPercentile(values(9, 91, 1, 9), 1_000))
	require.Equal(t, uint64(1), lowPercentile(values(9, 90, 1, 10), 1_000))
	require.Equal(t, uint64(5), lowPercentile(values(9, 90, 1, 5, 5, 5), 1_000))
	require.Equal(t, uint64(1), lowPercentile(values(9, 99, 1, 1), 0))
	require.Equal(t, uint64(9), lowPercentile(values(9, 1, 1, 99), 10_000))
}

// A pool read that fails for a whole day is not a lack of stake: the day closes
// with the last sample, under its own limits, and says so.
func TestADayWithoutAReadingReusesTheLastSample(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 600, 3, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	require.NoError(t, k.sampleModelGates(ctx))
	// The changes wait for the next day, on which the pool cannot be read.
	setEntry(t, k, ctx, gateEntry(1, 700, 3, 20_000))
	setEntry(t, k, ctx, gateEntry(2, 1, 1, 10_000))

	host.scoreFloor = 0
	host.snapshot(2, threeNodes(300, 1))
	failed := atDay(ctx, gateDay+1, 0).WithEventManager(sdk.NewEventManager())
	require.NoError(t, k.sampleModelGates(failed))
	require.Equal(t, []string{"read the pool"}, gateFailures(failed))
	// The failure holds back neither the whitelist nor the end of the day before.
	requireListed(t, k, failed, 2, true)
	waiting, err := k.PendingWhitelist.Has(failed, modelKey(gateModelID(2), 1))
	require.NoError(t, err)
	require.False(t, waiting)
	requireGate(t, k, failed, gateDay, 1, 50, 50, 1_000, gateOutcomeOK)
	// The next try waits.
	require.NoError(t, k.sampleModelGates(failed.WithBlockHeight(109)))
	require.Len(t, gateFailures(failed), 1)
	require.NoError(t, k.sampleModelGates(failed.WithBlockHeight(110)))
	require.Len(t, gateFailures(failed), 2)

	bucket, err := k.Bucket.Get(ctx)
	require.NoError(t, err)
	bucket.Day = gateDay
	require.NoError(t, k.Bucket.Set(ctx, bucket))
	host.scoreFloor = 100_000
	later := atDay(ctx, gateDay+2, 0).WithBlockHeight(1_000).WithEventManager(sdk.NewEventManager())
	require.NoError(t, k.sampleModelGates(later))
	require.Empty(t, gateFailures(later))
	// The stake is the 900 of the day before, the limits are those of the day.
	requireGate(t, k, later, gateDay+1, 1, 50, 50, 2_000, gateOutcomeOK)
	sample, _, err := k.modelGateSample(later, gateDay+1, modelKey(gateModelID(1), 1))
	require.NoError(t, err)
	require.Equal(t, "900", sample.LowestPoolStake.AtomicUnits)
	require.Equal(t, "700", sample.MinPoolStake.AtomicUnits)
	reused := gateEvents(later, types.EventTypeModelGateSampleReused)
	require.Len(t, reused, 1)
	require.Equal(t, strconv.FormatUint(gateDay+1, 10), reused[0][types.AttributeKeyDay])
	require.Equal(t, strconv.FormatUint(gateDay, 10), reused[0][types.AttributeKeySampleDay])
	// The new model has no sample to reuse, which is not called a lack of stake.
	requireGate(t, k, later, gateDay+1, 2, 50, 0, 0, types.ModelDayOutcome_MODEL_DAY_OUTCOME_UNSPECIFIED)
	require.Len(t, gateEvents(later, types.EventTypeModelGateUnsampled), 1)
}

// A reused sample can still be too low: a real shortfall stays one.
func TestAReusedShortfallStaysAShortfall(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1_000, 3, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	require.NoError(t, k.sampleModelGates(ctx))
	host.scoreFloor = 0
	require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay+1, 0)))
	bucket, err := k.Bucket.Get(ctx)
	require.NoError(t, err)
	bucket.Day = gateDay
	require.NoError(t, k.Bucket.Set(ctx, bucket))
	require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay+2, 0)))
	requireGate(t, k, ctx, gateDay+1, 1, 50, 0, 1_000, gateLowStake)
}

// A read that fails during the day leaves the reading before it in force.
func TestAFailedReadKeepsTheReadingBeforeIt(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 600, 3, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	require.NoError(t, k.sampleModelGates(ctx))
	host.snapshot(2, threeNodes(300, 1))
	for slot := range host.nodes {
		host.broken[slot] = true
	}
	require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay, 1_000)))
	require.Equal(t, []string{"read the pool"}, gateFailures(ctx))
	require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay+1, 0)))
	requireGate(t, k, ctx, gateDay, 1, 50, 50, 1_000, gateOutcomeOK)
	require.Empty(t, gateEvents(ctx, types.EventTypeModelGateSampleReused))
}

// Short epochs do not multiply the readings of a day.
func TestReadingsOfADayAreBounded(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 600, 3, 10_000)))
	for second := int64(0); second < 86_400; second += 60 {
		host.snapshotID = gateModelID(0)
		binary.BigEndian.PutUint64(host.snapshotID, uint64(second)+1)
		host.nodes = threeNodes(300, 1)
		require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay, second)))
	}
	require.Equal(t, 96*3, host.reads)
	finishGateDay(t, k, ctx)
	requireGate(t, k, ctx, gateDay, 1, 50, 50, 1_000, gateOutcomeOK)
	left, err := k.ModelGateReadings.Iterate(ctx, nil)
	require.NoError(t, err)
	defer left.Close()
	require.False(t, left.Valid())
}

func TestASnapshotIsReadOncePerDay(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 600, 3, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	for range 5 {
		require.NoError(t, k.sampleModelGates(ctx))
	}
	require.Equal(t, 3, host.reads)
	require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay+1, 0)))
	require.Equal(t, 6, host.reads)
}

func TestOneDepositIsDividedOverItsModels(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1, 1, 10_000), gateEntry(2, 1, 1, 10_000)))
	// Model 9 is not whitelisted and takes no part.
	host.snapshot(1, map[uint32]gateNode{0: {bond: 400, models: []byte{1, 2, 9}}, 1: {bond: 200, models: []byte{1}}})
	require.NoError(t, k.sampleModelGates(ctx))
	finishGateDay(t, k, ctx)
	for model, want := range map[byte]string{1: "400", 2: "200"} {
		sample, found, err := k.modelGateSample(ctx, gateDay, modelKey(gateModelID(model), 1))
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, want, sample.LowestPoolStake.AtomicUnits)
	}
	total, err := k.ModelGateTotals.Get(ctx, gateDay)
	require.NoError(t, err)
	require.Equal(t, uint64(600), total)
	// max_out is 1000: the caps are 666 and 333, and flow is limited at 0.33.
	requireGate(t, k, ctx, gateDay, 1, 10_000, 2_018, 666, gateCapped)
	requireGate(t, k, ctx, gateDay, 2, 1_009, 1_009, 333, gateOutcomeOK)
	requireGate(t, k, ctx, gateDay, 2, 1_010, 1_009, 333, gateCapped)
}

func TestStakeCountsUpToTheDispatchCap(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 301, 1, 10_000)))
	host.snapshot(1, map[uint32]gateNode{0: {bond: 1_000_000, models: []byte{1}}})
	require.NoError(t, k.sampleModelGates(ctx))
	finishGateDay(t, k, ctx)
	requireGate(t, k, ctx, gateDay, 1, 5, 0, 1_000, gateLowStake)
}

func TestNodesDispatchWouldNotChooseDoNotCount(t *testing.T) {
	good := gateNode{bond: 300, models: []byte{1}}
	with := func(mutate func(*hubtypes.CandidateWeightInputsV1)) gateNode {
		return gateNode{bond: 300, models: []byte{1}, mutate: mutate}
	}
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1, 1, 10_000)))
	host.snapshot(1, map[uint32]gateNode{
		0: good,
		1: {bond: gateMinStake - 1, models: []byte{1}},
		2: with(func(i *hubtypes.CandidateWeightInputsV1) { i.Unbonding = true }),
		3: with(func(i *hubtypes.CandidateWeightInputsV1) { i.Tombstoned = true }),
		4: with(func(i *hubtypes.CandidateWeightInputsV1) { i.Profiles[0].ProfileSupportFresh = false }),
		5: with(func(i *hubtypes.CandidateWeightInputsV1) { i.Profiles[0].InferenceCapable = false }),
		6: with(func(i *hubtypes.CandidateWeightInputsV1) { i.Profiles[0].ProfileVersion = 2 }),
		7: with(func(i *hubtypes.CandidateWeightInputsV1) { i.CandidateJailFactorPpm = 0 }),
		8: good,
	})
	host.broken[8] = true
	require.NoError(t, k.sampleModelGates(ctx))
	finishGateDay(t, k, ctx)
	sample, _, err := k.modelGateSample(ctx, gateDay, modelKey(gateModelID(1), 1))
	require.NoError(t, err)
	require.Equal(t, "300", sample.LowestPoolStake.AtomicUnits)
	require.Equal(t, uint32(1), sample.LowestEntityCount)
}

func TestNodesWithoutABondAreNotEntities(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1, 2, 10_000)))
	host.stakeless = true
	host.snapshot(1, map[uint32]gateNode{0: {bond: 300, models: []byte{1}}, 1: {models: []byte{1}}, 2: {models: []byte{1}}})
	require.NoError(t, k.sampleModelGates(ctx))
	finishGateDay(t, k, ctx)
	requireGate(t, k, ctx, gateDay, 1, 5, 0, 1_000, gateFew)
}

func TestEntities(t *testing.T) {
	for name, tc := range map[string]struct {
		nodes map[uint32]gateNode
		want  uint32
	}{
		"independent": {threeNodes(300, 1), 3},
		"one funder": {map[uint32]gateNode{
			0: {bond: 300, models: []byte{1}, funders: []string{"f"}}, 1: {bond: 300, models: []byte{1}, funders: []string{"f"}},
		}, 1},
		"a chain of funders": {map[uint32]gateNode{
			0: {bond: 300, models: []byte{1}, funders: []string{"f"}}, 1: {bond: 300, models: []byte{1}, funders: []string{"g"}},
			2: {bond: 300, models: []byte{1}, funders: []string{"g", "f"}}, 3: {bond: 300, models: []byte{1}},
		}, 2},
		"an operator that funds another": {map[uint32]gateNode{
			0: {bond: 300, models: []byte{1}}, 1: {bond: 300, models: []byte{1}, funders: []string{nodeName(0)}},
		}, 1},
		"one service address": {map[uint32]gateNode{
			0: {bond: 300, models: []byte{1}, service: "s"}, 1: {bond: 300, models: []byte{1}, funders: []string{"s"}},
		}, 1},
		"a node that names two others does not merge them": {map[uint32]gateNode{
			0: {bond: 300, models: []byte{1}}, 1: {bond: 300, models: []byte{1}},
			2: {bond: 300, models: []byte{1}, foreign: []string{nodeName(0), nodeName(1)}},
		}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1, 1, 10_000)))
			host.snapshot(1, tc.nodes)
			require.NoError(t, k.sampleModelGates(ctx))
			finishGateDay(t, k, ctx)
			sample, _, err := k.modelGateSample(ctx, gateDay, modelKey(gateModelID(1), 1))
			require.NoError(t, err)
			require.Equal(t, tc.want, sample.LowestEntityCount)
		})
	}
}

func TestAnEmptyPoolGivesNoReading(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1, 1, 10_000), gateEntry(2, 1, 1, 10_000)))
	require.NoError(t, k.sampleModelGates(ctx))
	require.Empty(t, gateFailures(ctx))
	// The empty first snapshot does not spoil the day. Model 2 has no node: that is
	// a reading, of zero.
	host.snapshot(1, threeNodes(300, 1))
	require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay, 60)))
	finishGateDay(t, k, ctx)
	requireGate(t, k, ctx, gateDay, 1, 5, 5, 1_000, gateOutcomeOK)
	requireGate(t, k, ctx, gateDay, 2, 5, 0, 0, gateLowStake)
	require.Empty(t, gateEvents(ctx, types.EventTypeModelGateUnsampled))
}

func TestAnInvalidSnapshotHeaderLeavesNoReading(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1, 1, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	host.scoreFloor = 0
	require.NoError(t, k.sampleModelGates(ctx))
	require.Len(t, gateFailures(ctx), 1)
	host.scoreFloor = 100_000
	require.NoError(t, k.sampleModelGates(ctx.WithBlockHeight(1_000)))
	require.Len(t, gateFailures(ctx), 1)
	finishGateDay(t, k, ctx)
	requireGate(t, k, ctx, gateDay, 1, 5, 5, 1_000, gateOutcomeOK)
}

func TestGateRefusesTheWrongDay(t *testing.T) {
	k, ctx, _ := newGateFixture(t, gateGenesis(gateEntry(1, 1, 1, 10_000)))
	for _, day := range []uint64{0, gateDay - 1, gateDay + 1, math.MaxUint64} {
		_, _, _, err := k.gateModel(ctx, day, modelKey(gateModelID(1), 1), 1)
		require.ErrorIs(t, err, types.ErrModelGate)
	}
}

func TestGateUsesTheDaysQuotaAndParameters(t *testing.T) {
	gs := gateGenesis(gateEntry(1, 1, 1, 20_000))
	gs.Bucket.GenesisDay = gateDay - 30 // a new period starts
	gs.Bucket.Water = shared.NewAmount(100_000)
	next := gs.Params
	next.EmissionRatePpm, next.ReliefMultiple = 500_000, 2
	gs.NextParams, gs.NextParamsMeta = &next, &types.EmissionParamsMetaState{ParamsVersion: 2, EffectiveDay: gateDay + 1}
	k, ctx, host := newGateFixture(t, gs)
	host.snapshot(1, threeNodes(300, 1))
	require.NoError(t, k.sampleModelGates(ctx))
	finishGateDay(t, k, ctx)
	// Quota 970 after the decay, ten times relief, twice the share.
	requireGate(t, k, ctx, gateDay, 1, math.MaxUint64, 58_787, 19_400, gateCapped)
	// The update counts from its effective day.
	require.NoError(t, k.NextParamsMeta.Set(ctx, types.EmissionParamsMetaState{ParamsVersion: 2, EffectiveDay: gateDay}))
	requireGate(t, k, ctx, gateDay, 1, math.MaxUint64, 7_760, 3_880, gateCapped)
	// What the day's record holds wins.
	record := types.DayRecord{Day: gateDay, Params: gs.Params}
	record.Params.EmissionRatePpm = 1_000_000
	require.NoError(t, k.DayRecords.Set(ctx, gateDay, record))
	requireGate(t, k, ctx, gateDay, 1, math.MaxUint64, 19_400, 19_400, gateCapped)
}

func TestGateArithmeticSaturates(t *testing.T) {
	require.Equal(t, uint64(math.MaxUint64), modelPayCap(math.MaxUint64, math.MaxUint64, 1, 1_000_000))
	require.Equal(t, uint64(math.MaxUint64), modelPayCap(math.MaxUint64, 7, 7, 10_000))
	require.Zero(t, modelPayCap(5, 5, 0, 10_000))
	require.Equal(t, uint64(math.MaxUint64), flowForPay(math.MaxUint64, 1))
	require.Equal(t, uint64(math.MaxUint64), flowForPay(1, 0))
}

// The pay of what counts never exceeds the model's cap, and the caps at one
// time the share never add up to more than the day can pay.
func TestGateLimitsHoldForRandomPools(t *testing.T) {
	random := rand.New(rand.NewSource(13))
	for range 200 {
		gs := gateGenesis(gateEntry(1, 1, 1, 10_000), gateEntry(2, 1, 1, 10_000), gateEntry(3, 1, 1, 10_000))
		gs.Bucket.SupplySideStandard = shared.NewAmount(random.Uint64() >> 24)
		gs.Bucket.Water = shared.NewAmount(random.Uint64() >> 20)
		k, ctx, host := newGateFixture(t, gs)
		nodes, deposits := map[uint32]gateNode{}, uint64(0)
		for slot := range uint32(1 + random.Intn(20)) {
			var models []byte
			for model := byte(1); model <= 3; model++ {
				if random.Intn(2) == 0 {
					models = append(models, model)
				}
			}
			nodes[slot] = gateNode{bond: gateMinStake + random.Uint64()>>40, models: models}
			deposits += nodes[slot].bond
		}
		host.snapshot(1, nodes)
		require.NoError(t, k.sampleModelGates(ctx))
		finishGateDay(t, k, ctx)
		total, err := k.ModelGateTotals.Get(ctx, gateDay)
		require.NoError(t, err)
		require.LessOrEqual(t, total, deposits)
		maxOut, rate, err := k.modelGateDayLimits(ctx, gateDay)
		require.NoError(t, err)
		sum := uint64(0)
		for model := byte(1); model <= 3; model++ {
			flow := random.Uint64() >> uint(random.Intn(40))
			counted, limit, outcome, err := k.gateModel(ctx, gateDay, modelKey(gateModelID(model), 1), flow)
			require.NoError(t, err)
			require.LessOrEqual(t, counted, flow)
			require.LessOrEqual(t, counted, flowForPay(limit, rate))
			if outcome == gateOutcomeOK {
				require.Equal(t, flow, counted)
			} else {
				require.Less(t, counted, flow)
			}
			sum += limit
		}
		require.LessOrEqual(t, sum, maxOut)
	}
}

func TestSamplesOfClosedDaysAreRemoved(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1, 1, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	for day := gateDay; day < gateDay+3; day++ {
		require.NoError(t, k.sampleModelGates(atDay(ctx, day, 0)))
	}
	bucket, err := k.Bucket.Get(ctx)
	require.NoError(t, err)
	bucket.Day = gateDay + 1
	require.NoError(t, k.Bucket.Set(ctx, bucket))
	require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay+2, 1)))
	for day, want := range map[uint64]bool{gateDay: false, gateDay + 1: false, gateDay + 2: true} {
		_, found, err := k.modelGateSample(ctx, day, modelKey(gateModelID(1), 1))
		require.NoError(t, err)
		require.Equal(t, want, found)
	}
	totals, err := k.ModelGateTotals.Iterate(ctx, nil)
	require.NoError(t, err)
	defer totals.Close()
	require.False(t, totals.Valid())
}

func TestPoolReadIsBounded(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 1, 1, 10_000)))
	nodes := map[uint32]gateNode{}
	for slot := range uint32(types.MaxModelGateMembers + 5) {
		nodes[slot] = gateNode{bond: 300, models: []byte{9}}
	}
	host.snapshot(1, nodes)
	require.NoError(t, k.sampleModelGates(ctx))
	require.Equal(t, types.MaxModelGateMembers, host.reads)
}

func TestModelGateSurvivesGenesis(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 600, 3, 10_000), gateEntry(2, 1, 1, 10_000)))
	host.snapshot(1, threeNodes(100, 1))
	require.NoError(t, k.sampleModelGates(ctx))
	zero := shared.NewAmount(0)
	flow := types.DayModelFlow{
		Day: gateDay, ModelId: gateModelID(2), ProfileVersion: 1, Amount: shared.NewAmount(9), CountedAmount: zero, LowestPoolStake: zero,
		ModelCap: zero, ConcentrationExcludedAmount: zero, GpuAmount: zero, GatewayAmount: zero, MinPoolStake: zero,
	}
	require.NoError(t, k.DayModelFlows.Set(ctx, modelGateRow(flow), flow))
	closed := flow
	closed.Day, closed.Outcome = gateDay-1, gateOutcomeOK
	require.NoError(t, k.DayModelFlows.Set(ctx, modelGateRow(closed), closed))

	first, err := k.ExportGenesis(ctx)
	require.NoError(t, err)
	require.Len(t, first.DayModelFlows, 3)
	require.Equal(t, closed, first.DayModelFlows[0])

	again, ctx2, host2 := newGateFixture(t, first)
	second, err := again.ExportGenesis(ctx2)
	require.NoError(t, err)
	a, err := first.Marshal()
	require.NoError(t, err)
	b, err := second.Marshal()
	require.NoError(t, err)
	require.Equal(t, a, b)

	// What was exported stands for the day until the pool is read again.
	host2.snapshot(2, threeNodes(300, 1))
	require.NoError(t, again.sampleModelGates(atDay(ctx2, gateDay, 40_000)))
	require.NoError(t, again.sampleModelGates(atDay(ctx2, gateDay+1, 0)))
	requireGate(t, again, ctx2, gateDay, 1, 5, 0, 1_000, gateLowStake)
}

// The last sample survives an export taken while the pool cannot be read.
func TestTheLastSampleSurvivesGenesis(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 600, 3, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	require.NoError(t, k.sampleModelGates(ctx))
	setEntry(t, k, ctx, gateEntry(2, 1, 1, 10_000))
	host.scoreFloor = 0
	require.NoError(t, k.sampleModelGates(atDay(ctx, gateDay+1, 0)))
	bucket, err := k.Bucket.Get(ctx)
	require.NoError(t, err)
	bucket.Day = gateDay
	require.NoError(t, k.Bucket.Set(ctx, bucket))

	first, err := k.ExportGenesis(ctx)
	require.NoError(t, err)
	// Model 2 was never read and gets no row that would pass for zero stake.
	require.Len(t, first.DayModelFlows, 1)
	again, ctx2, host2 := newGateFixture(t, first)
	second, err := again.ExportGenesis(ctx2)
	require.NoError(t, err)
	require.Equal(t, first, second)

	// Two more days pass without a reading.
	host2.scoreFloor = 0
	host2.snapshot(2, threeNodes(300, 1))
	for day := gateDay + 1; day <= gateDay+3; day++ {
		require.NoError(t, again.sampleModelGates(atDay(ctx2, day, 0).WithBlockHeight(int64(day))))
	}
	requireGate(t, again, ctx2, gateDay+1, 1, 5, 5, 1_000, gateOutcomeOK)
	requireGate(t, again, ctx2, gateDay+1, 2, 5, 0, 0, types.ModelDayOutcome_MODEL_DAY_OUTCOME_UNSPECIFIED)
	require.Len(t, gateEvents(ctx2, types.EventTypeModelGateSampleReused), 1)
}

func modelGateRow(flow types.DayModelFlow) modelGateKey {
	return collections.Join(flow.Day, modelKey(flow.ModelId, flow.ProfileVersion))
}
