package app

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

func TestTrueOpenModuleAccountsAreRegisteredAndBlocked(t *testing.T) {
	perms := GetMaccPerms()
	blocked := BlockedAddresses()

	cases := []struct {
		name        string
		wantBlocked bool
		wantNoPerms bool
	}{
		// hub-owned accounts.
		{name: hubtypes.ModuleName, wantBlocked: true, wantNoPerms: true},
		{name: hubtypes.RewardsModuleName, wantBlocked: true, wantNoPerms: true},
		{name: hubtypes.EmissionModuleName, wantBlocked: true, wantNoPerms: true},
		{name: hubtypes.TreasuryModuleName, wantBlocked: true, wantNoPerms: true},
		{name: hubtypes.ServiceBondModuleName, wantBlocked: true, wantNoPerms: true},
		// task-owned accounts.
		{name: tasktypes.ModuleName, wantBlocked: true, wantNoPerms: true},
		{name: tasktypes.EscrowModuleName, wantBlocked: true, wantNoPerms: true},
		{name: tasktypes.ChallengeEffectModuleName, wantBlocked: true, wantNoPerms: true},
		// shield-owned accounts.
		{name: shieldtypes.ModuleName, wantBlocked: true, wantNoPerms: true},
		{name: shieldtypes.PoolModuleName, wantBlocked: true, wantNoPerms: true},
		{name: issuancetypes.ModuleName, wantBlocked: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotPerms, ok := perms[tc.name]
			if !ok {
				t.Fatalf("module account %q is not registered", tc.name)
			}
			if tc.wantNoPerms && len(gotPerms) != 0 {
				t.Fatalf("module account %q permissions = %v, want none", tc.name, gotPerms)
			}
			if blocked[tc.name] != tc.wantBlocked {
				t.Fatalf("blocked[%q] = %v, want %v", tc.name, blocked[tc.name], tc.wantBlocked)
			}
		})
	}
}

// Coins sent to the account of a module that is left out could never leave it, and a
// later upgrade that adds the module could not open its account.
func TestTheAccountsOfTheModulesLeftOutTakeNoCoins(t *testing.T) {
	app, ctx := custodyChain(t)
	for _, name := range []string{"emission", "vesting", "overflow_vault", "validator_cash_pool", "stakebook", "bootstrap_pool"} {
		require.NotContains(t, GetMaccPerms(), name)
		send := banktypes.NewMsgSend(testAccount(1), authtypes.NewModuleAddress(name), sdk.NewCoins(sdk.NewInt64Coin(hubtypes.DefaultBusinessDenom, 1)))
		_, err := app.MsgServiceRouter().Handler(send)(ctx, send)
		require.ErrorContains(t, err, "not allowed to receive funds", name)
	}
}
