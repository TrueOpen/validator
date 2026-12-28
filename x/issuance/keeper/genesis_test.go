package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// used has records of every kind.
func used(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.mustMint(f.alice, 100, "IN-1")
	f.at(day + 10)
	f.mustMint(f.bob, 50, "IN-2")
	first := f.mustBurn(f.alice, 40, "out-1")
	f.mustBurn(f.bob, 20, "out-1")
	_, _, err := f.k.RemintFor(f.ctx, 5, first)
	require.NoError(t, err)
	_, err = f.k.PauseFor(f.ctx, f.bob, "a drill")
	require.NoError(t, err)
	params := testParams()
	params.MinBurnAmount = shared.NewAmount(6)
	require.NoError(t, f.k.SetParamsFor(f.ctx, 6, 1, params))
	return f
}

func TestGenesisRoundTripKeepsEveryRow(t *testing.T) {
	f := used(t)
	exported, err := f.k.ExportGenesis(f.ctx)
	require.NoError(t, err)
	require.NoError(t, exported.Validate())

	next := emptyFixture(t)
	next.host.write(next.ctx, supplyKey, f.host.read(f.ctx, supplyKey))
	require.NoError(t, next.k.InitGenesis(next.ctx, *exported))
	require.Equal(t, dump(f.ctx, f.key), dump(next.ctx, next.key), "the indexes too")
	again, err := next.k.ExportGenesis(next.ctx)
	require.NoError(t, err)
	require.Equal(t, exported, again)

	next.ctx = f.ctx.WithMultiStore(next.ctx.MultiStore())
	require.ErrorIs(t, next.mint(next.alice, 1, "IN-3"), types.ErrPaused)
	require.NoError(t, next.k.ResumeFor(next.ctx, 1, "go"))
	require.ErrorIs(t, next.mint(next.alice, 1, "IN-1"), types.ErrDepositMinted)
	_, _, err = next.k.RemintFor(next.ctx, 1, 1)
	require.ErrorIs(t, err, types.ErrBurnReminted)
}

func TestTheOpeningSupplyIsWhatExists(t *testing.T) {
	f := emptyFixture(t)
	f.host.write(f.ctx, supplyKey, 77)
	require.NoError(t, f.k.InitGenesis(f.ctx, *types.DefaultGenesis()))
	require.Equal(t, shared.NewAmount(77), f.totals().OpeningSupply)
	require.NoError(t, f.k.CheckSupply(f.ctx))

	exported, err := f.k.ExportGenesis(f.ctx)
	require.NoError(t, err)
	next := emptyFixture(t)
	next.host.write(next.ctx, supplyKey, 77)
	require.NoError(t, next.k.InitGenesis(next.ctx, *exported), "stated and right")
	wrong := emptyFixture(t)
	wrong.host.write(wrong.ctx, supplyKey, 78)
	require.ErrorIs(t, wrong.k.InitGenesis(wrong.ctx, *exported), types.ErrSupply)
}

func TestAGenesisThatContradictsItselfIsRefused(t *testing.T) {
	f := used(t)
	for want, change := range map[string]func(*types.GenesisState){
		"schema_version":                 func(gs *types.GenesisState) { gs.Params.SchemaVersion = 2 },
		"params_version":                 func(gs *types.GenesisState) { gs.ParamsMeta.ParamsVersion = 0 },
		"paused_by_address":              func(gs *types.GenesisState) { gs.Pause.PausedByAddress = "" },
		"must be empty while":            func(gs *types.GenesisState) { gs.Pause.Paused = false },
		"mints[1]: sequence must be 2":   func(gs *types.GenesisState) { gs.Mints[1].Sequence = 3 },
		"mints[0]: proposal_id":          func(gs *types.GenesisState) { gs.Mints[0].ProposalId = 0 },
		"mints[0]: recipient_address":    func(gs *types.GenesisState) { gs.Mints[0].RecipientAddress = "x" },
		"mints[0]: deposit_reference":    func(gs *types.GenesisState) { gs.Mints[0].DepositReference = "in" },
		"IN-1 is there twice":            func(gs *types.GenesisState) { gs.Mints[1].DepositReference = "IN-1" },
		"mints[0]: amount must be":       func(gs *types.GenesisState) { gs.Mints[0].Amount = shared.NewAmount(0) },
		"burns[0]: sequence must be 1":   func(gs *types.GenesisState) { gs.Burns = gs.Burns[1:] },
		"burns[0]: burner_address":       func(gs *types.GenesisState) { gs.Burns[0].BurnerAddress = "" },
		"burns[0]: withdrawal_reference": func(gs *types.GenesisState) { gs.Burns[0].WithdrawalReference = "" },
		"used withdrawal_reference":      func(gs *types.GenesisState) { gs.Burns[1].BurnerAddress = gs.Burns[0].BurnerAddress },
		"remint.proposal_id":             func(gs *types.GenesisState) { gs.Burns[0].Remint.ProposalId = 0 },
		"totals are not":                 func(gs *types.GenesisState) { gs.Totals.MintCount++ },
		"totals are not those":           func(gs *types.GenesisState) { gs.Burns[0].Remint = nil },
		"day_usage is not":               func(gs *types.GenesisState) { gs.DayUsage.Amount = shared.NewAmount(0) },
	} {
		gs, err := f.k.ExportGenesis(f.ctx)
		require.NoError(t, err)
		change(gs)
		require.ErrorContains(t, gs.Validate(), want)
		require.Error(t, emptyFixture(t).k.InitGenesis(f.ctx, *gs))
	}
}
