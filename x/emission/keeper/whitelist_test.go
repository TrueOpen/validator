package keeper

import (
	"encoding/binary"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	applied = shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED
	noop    = shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
)

func gateAddress(t *testing.T, k Keeper, raw []byte) string {
	t.Helper()
	text, err := k.addressCodec.BytesToString(raw)
	require.NoError(t, err)
	return text
}

func setEntry(t *testing.T, k Keeper, ctx sdk.Context, entry types.WhitelistEntry) *types.MsgSetWhitelistEntryResponse {
	t.Helper()
	response, err := NewMsgServerImpl(k).SetWhitelistEntry(ctx, &types.MsgSetWhitelistEntry{Authority: gateAddress(t, k, k.authority), Entry: entry})
	require.NoError(t, err)
	return response
}

func requireListed(t *testing.T, k Keeper, ctx sdk.Context, model byte, want bool) {
	t.Helper()
	listed, err := k.IsWhitelisted(ctx, gateModelID(model), 1)
	require.NoError(t, err)
	require.Equal(t, want, listed)
	spec, listed, err := k.WhitelistedSpec(ctx, gateModelID(model), 1)
	require.NoError(t, err)
	require.Equal(t, want, listed)
	if want {
		require.Equal(t, gateModelID(0xee), spec)
	} else {
		require.Nil(t, spec)
	}
}

func TestWhitelistedSpecFollowsTheEntryInForce(t *testing.T) {
	k, ctx, _ := newGateFixture(t, gateGenesis(gateEntry(1, 100, 1, 10_000)))
	changed := gateEntry(1, 100, 1, 10_000)
	changed.StandardSpecHash = gateModelID(0xdd)
	setEntry(t, k, ctx, changed)
	for _, tc := range []struct {
		day  uint64
		spec []byte
	}{{gateDay, gateModelID(0xee)}, {gateDay + 1, gateModelID(0xdd)}} {
		spec, listed, err := k.WhitelistedSpec(atDay(ctx, tc.day, 0), gateModelID(1), 1)
		require.NoError(t, err)
		require.True(t, listed)
		require.Equal(t, tc.spec, spec)
	}
	for _, unknown := range []struct {
		model   []byte
		version uint32
	}{{gateModelID(1), 2}, {gateModelID(9), 1}, {[]byte{1}, 1}, {nil, 1}} {
		spec, listed, err := k.WhitelistedSpec(ctx, unknown.model, unknown.version)
		require.NoError(t, err)
		require.False(t, listed)
		require.Nil(t, spec)
	}
}

func TestWhitelistEntryAppliesFromTheNextDay(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 100, 1, 10_000)))
	host.snapshot(1, threeNodes(300, 1, 2))
	require.NoError(t, k.sampleModelGates(ctx))

	disabled := gateEntry(1, 100, 1, 10_000)
	disabled.Status = types.WhitelistStatus_WHITELIST_STATUS_DISABLED
	response := setEntry(t, k, ctx, disabled)
	require.Equal(t, gateDay+1, response.EffectiveDay)
	require.Equal(t, applied, response.Status)
	setEntry(t, k, ctx, gateEntry(2, 100, 1, 10_000))
	require.Len(t, ctx.EventManager().Events(), 2)

	evening := atDay(ctx, gateDay, 86_399)
	requireListed(t, k, evening, 1, true)
	requireListed(t, k, evening, 2, false)
	// The entry applies at midnight, with or without the block step.
	morning := atDay(ctx, gateDay+1, 0)
	requireListed(t, k, morning, 1, false)
	requireListed(t, k, morning, 2, true)
	require.NoError(t, k.sampleModelGates(morning))
	requireListed(t, k, morning, 1, false)
	requireListed(t, k, morning, 2, true)

	// The ended day still closes with its own entry.
	requireGate(t, k, morning, gateDay, 1, 5, 5, 1_000, gateOutcomeOK)
	requireGate(t, k, morning, gateDay, 2, 5, 0, 0, types.ModelDayOutcome_MODEL_DAY_OUTCOME_UNSPECIFIED)
	list, err := NewQueryServerImpl(k).Whitelist(morning, &types.QueryWhitelistRequest{})
	require.NoError(t, err)
	require.Len(t, list.Entries, 2)
	require.Empty(t, list.Pending)
}

func TestChangedLimitsDoNotReachTheEndedDay(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis(gateEntry(1, 100, 1, 10_000)))
	host.snapshot(1, threeNodes(300, 1))
	require.NoError(t, k.sampleModelGates(ctx))
	setEntry(t, k, ctx, gateEntry(1, 1_000_000, 1, 10_000))
	morning := atDay(ctx, gateDay+1, 0)
	require.NoError(t, k.sampleModelGates(morning))
	requireGate(t, k, morning, gateDay, 1, 5, 5, 1_000, gateOutcomeOK)
	sample, _, err := k.modelGateSample(morning, gateDay+1, modelKey(gateModelID(1), 1))
	require.NoError(t, err)
	require.Equal(t, "1000000", sample.MinPoolStake.AtomicUnits)
}

func TestSecondChangeOfADayReplacesTheFirst(t *testing.T) {
	k, ctx, _ := newGateFixture(t, gateGenesis(gateEntry(1, 100, 1, 10_000)))
	setEntry(t, k, ctx, gateEntry(1, 200, 1, 10_000))
	require.Equal(t, applied, setEntry(t, k, ctx, gateEntry(1, 300, 1, 10_000)).Status)
	events := len(ctx.EventManager().Events())
	require.Equal(t, noop, setEntry(t, k, ctx, gateEntry(1, 300, 1, 10_000)).Status)
	require.Len(t, ctx.EventManager().Events(), events)

	list, err := NewQueryServerImpl(k).Whitelist(ctx, &types.QueryWhitelistRequest{})
	require.NoError(t, err)
	require.Len(t, list.Entries, 1)
	require.Equal(t, "100", list.Entries[0].MinPoolStake.AtomicUnits)
	require.Len(t, list.Pending, 1)
	require.Equal(t, "300", list.Pending[0].MinPoolStake.AtomicUnits)

	// A due entry the block step has not moved is not lost to a newer one.
	next := atDay(ctx, gateDay+1, 5)
	setEntry(t, k, next, gateEntry(1, 400, 1, 10_000))
	entry, found, err := k.WhitelistEntryInForce(next, gateModelID(1), 1)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "300", entry.MinPoolStake.AtomicUnits)
}

func TestSetWhitelistEntryRefusals(t *testing.T) {
	k, ctx, host := newGateFixture(t, gateGenesis())
	server := NewMsgServerImpl(k)
	authority := gateAddress(t, k, k.authority)
	stranger := gateAddress(t, k, address.Module("stranger")[:20])
	dated := gateEntry(1, 1, 1, 1)
	dated.EffectiveDay = gateDay + 1
	tiny := gateEntry(1, 1, 1, 1)
	tiny.ReferenceQuantity = 1
	for name, tc := range map[string]struct {
		request *types.MsgSetWhitelistEntry
		want    error
	}{
		"nil":           {nil, types.ErrInvalidWhitelistEntry},
		"stranger":      {&types.MsgSetWhitelistEntry{Authority: stranger, Entry: gateEntry(1, 1, 1, 1)}, types.ErrInvalidAuthority},
		"no authority":  {&types.MsgSetWhitelistEntry{Entry: gateEntry(1, 1, 1, 1)}, types.ErrInvalidAuthority},
		"invalid entry": {&types.MsgSetWhitelistEntry{Authority: authority}, types.ErrInvalidWhitelistEntry},
		"reference":     {&types.MsgSetWhitelistEntry{Authority: authority, Entry: tiny}, types.ErrInvalidWhitelistEntry},
		"effective day": {&types.MsgSetWhitelistEntry{Authority: authority, Entry: dated}, types.ErrInvalidWhitelistEntry},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := server.SetWhitelistEntry(ctx, tc.request)
			require.ErrorIs(t, err, tc.want)
		})
	}
	host.enabled = false
	_, err := server.SetWhitelistEntry(ctx, &types.MsgSetWhitelistEntry{Authority: authority, Entry: gateEntry(1, 1, 1, 1)})
	require.ErrorIs(t, err, types.ErrDisabled)
	_, err = server.SetSubsidyPayer(ctx, &types.MsgSetSubsidyPayer{Authority: authority, PayerAddress: stranger, Registered: true})
	require.ErrorIs(t, err, types.ErrDisabled)
	require.NoError(t, k.BeginBlocker(ctx))
	gs, err := k.ExportGenesis(ctx)
	require.NoError(t, err)
	require.Empty(t, gs.PendingWhitelist)
	require.Empty(t, gs.SubsidyPayers)
	require.Empty(t, gs.DayModelFlows)
	require.Empty(t, ctx.EventManager().Events())
}

func TestWhitelistIsBounded(t *testing.T) {
	numbered := func(i int) types.WhitelistEntry {
		entry := gateEntry(1, 1, 1, 1)
		binary.BigEndian.PutUint32(entry.ModelId, uint32(i+1))
		return entry
	}
	var entries []types.WhitelistEntry
	for i := range types.MaxWhitelistEntries - 1 {
		entries = append(entries, numbered(i))
	}
	k, ctx, _ := newGateFixture(t, gateGenesis(entries...))
	setEntry(t, k, ctx, numbered(types.MaxWhitelistEntries))
	_, err := NewMsgServerImpl(k).SetWhitelistEntry(ctx, &types.MsgSetWhitelistEntry{Authority: gateAddress(t, k, k.authority), Entry: numbered(types.MaxWhitelistEntries + 1)})
	require.ErrorIs(t, err, types.ErrWhitelistFull)
	// Known models can still change, waiting or not.
	changed := numbered(0)
	changed.MinEntities = 2
	setEntry(t, k, ctx, changed)
	changed = numbered(types.MaxWhitelistEntries)
	changed.MinEntities = 2
	setEntry(t, k, ctx, changed)
}

func TestSubsidyPayers(t *testing.T) {
	k, ctx, _ := newGateFixture(t, gateGenesis())
	server := NewMsgServerImpl(k)
	authority := gateAddress(t, k, k.authority)
	payer := gateAddress(t, k, address.Module("payer")[:20])
	set := func(ctx sdk.Context, registered bool) shared.MutationStatusV1 {
		response, err := server.SetSubsidyPayer(ctx, &types.MsgSetSubsidyPayer{Authority: authority, PayerAddress: payer, Registered: registered})
		require.NoError(t, err)
		return response.Status
	}
	is := func(want bool) {
		got, err := k.IsSubsidyPayer(ctx, payer)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	is(false)
	require.Equal(t, noop, set(ctx, false))
	require.Equal(t, applied, set(ctx, true))
	is(true)
	require.Equal(t, noop, set(ctx.WithBlockHeight(11), true))
	list, err := NewQueryServerImpl(k).SubsidyPayers(ctx, &types.QuerySubsidyPayersRequest{})
	require.NoError(t, err)
	require.Equal(t, []types.SubsidyPayer{{PayerAddress: payer, RegisteredHeight: 10}}, list.Payers)
	require.Equal(t, applied, set(ctx, false))
	is(false)
	require.Len(t, ctx.EventManager().Events(), 2)

	_, err = server.SetSubsidyPayer(ctx, &types.MsgSetSubsidyPayer{Authority: payer, PayerAddress: payer, Registered: true})
	require.ErrorIs(t, err, types.ErrInvalidAuthority)
	_, err = server.SetSubsidyPayer(ctx, &types.MsgSetSubsidyPayer{Authority: authority, PayerAddress: " " + payer, Registered: true})
	require.ErrorIs(t, err, types.ErrInvalidSubsidyPayer)
	_, err = server.SetSubsidyPayer(ctx, nil)
	require.ErrorIs(t, err, types.ErrInvalidSubsidyPayer)
}

func TestSubsidyPayersAreBounded(t *testing.T) {
	k, ctx, _ := newGateFixture(t, gateGenesis())
	server := NewMsgServerImpl(k)
	request := func(i int, registered bool) *types.MsgSetSubsidyPayer {
		raw := make([]byte, 20)
		binary.BigEndian.PutUint32(raw, uint32(i+1))
		return &types.MsgSetSubsidyPayer{Authority: gateAddress(t, k, k.authority), PayerAddress: gateAddress(t, k, raw), Registered: registered}
	}
	for i := range types.MaxSubsidyPayers {
		_, err := server.SetSubsidyPayer(ctx, request(i, true))
		require.NoError(t, err)
	}
	_, err := server.SetSubsidyPayer(ctx, request(types.MaxSubsidyPayers, true))
	require.ErrorIs(t, err, types.ErrWhitelistFull)
	_, err = server.SetSubsidyPayer(ctx, request(0, false))
	require.NoError(t, err)
	_, err = server.SetSubsidyPayer(ctx, request(types.MaxSubsidyPayers, true))
	require.NoError(t, err)
}

func TestWhitelistGenesisRefusals(t *testing.T) {
	undated, invalid := gateEntry(1, 1, 1, 1), gateEntry(1, 1, 1, 1)
	invalid.MinEntities = 0
	for name, mutate := range map[string]func(*types.GenesisState){
		"invalid entry":         func(gs *types.GenesisState) { gs.Whitelist = []types.WhitelistEntry{invalid} },
		"undated waiting entry": func(gs *types.GenesisState) { gs.PendingWhitelist = []types.WhitelistEntry{undated} },
		"duplicate entry":       func(gs *types.GenesisState) { gs.Whitelist = []types.WhitelistEntry{undated, undated} },
	} {
		t.Run(name, func(t *testing.T) {
			k, ctx, _ := newGateFixture(t, gateGenesis())
			gs := gateGenesis()
			mutate(gs)
			require.Error(t, k.importWhitelist(ctx, *gs))
		})
	}
}
