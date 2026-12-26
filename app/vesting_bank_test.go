package app

import (
	"testing"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// TestVestingPaysFromTheBank changes the beneficiary of a grant halfway and
// releases all of it on the bank of the application.
func TestVestingPaysFromTheBank(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewContextLegacy(true, cmtproto.Header{Height: 2, ChainID: SimAppChainID})
	params, err := app.EmissionKeeper.Params.Get(ctx)
	require.NoError(t, err)
	params.BeneficiaryChangeDelaySeconds = emissiontypes.PresetBeneficiaryChangeDelay
	params.BeneficiaryChangeExpirySeconds = emissiontypes.PresetBeneficiaryChangeExpiry
	require.NoError(t, app.EmissionKeeper.Params.Set(ctx, params))
	grant, err := app.EmissionKeeper.VestingGrants.Get(ctx, 1)
	require.NoError(t, err)
	terms, _, err := grant.Schedule()
	require.NoError(t, err)
	previous, err := sdk.AccAddressFromBech32(grant.BeneficiaryAddress)
	require.NoError(t, err)
	next := sdk.AccAddress(append(make([]byte, 19), 200))
	balance := func(addr sdk.AccAddress) uint64 {
		return app.BankKeeper.GetBalance(ctx, addr, shared.NativeDenom).Amount.Uint64()
	}
	start := balance(previous)

	halfway := terms.StartUnix + 30*30*86_400
	ctx = ctx.WithBlockTime(time.Unix(halfway, 0).UTC())
	require.NoError(t, app.EmissionKeeper.ProposeBeneficiaryFor(ctx, previous, 1, next))
	require.ErrorIs(t, app.EmissionKeeper.AcceptBeneficiaryFor(ctx, next, 1), emissiontypes.ErrBeneficiaryChangeWaiting)
	effective := halfway + int64(emissiontypes.PresetBeneficiaryChangeDelay)
	ctx = ctx.WithBlockTime(time.Unix(effective, 0).UTC())
	require.NoError(t, app.EmissionKeeper.AcceptBeneficiaryFor(ctx, next, 1))
	before, err := terms.VestedAmount(effective)
	require.NoError(t, err)
	require.Positive(t, before)
	require.Less(t, before, terms.Total)
	require.Equal(t, start+before, balance(previous))

	ctx = ctx.WithBlockTime(time.Unix(terms.StartUnix+60*31*86_400, 0).UTC())
	_, err = app.EmissionKeeper.ClaimVestedFor(ctx, previous, 1)
	require.ErrorIs(t, err, emissiontypes.ErrNotBeneficiary)
	amount, err := app.EmissionKeeper.ClaimVestedFor(ctx, next, 1)
	require.NoError(t, err)
	require.Equal(t, terms.Total-before, amount)
	require.Equal(t, amount, balance(next))
	require.Zero(t, balance(app.AuthKeeper.GetModuleAddress(emissiontypes.VestingModuleName)))
}
