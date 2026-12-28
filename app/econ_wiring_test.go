package app

import (
	"strings"
	"testing"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	timelockkeeper "github.com/TrueOpen/node/x/timelock/keeper"
)

func TestTheCancellerCheckIsWired(t *testing.T) {
	app, _ := custodyChain(t)
	require.NoError(t, app.TimelockKeeper.CheckWiring())
	require.ErrorContains(t, timelockkeeper.Keeper{}.CheckWiring(), "SetCancellerCheck was not called")
}

func TestTheSpendYearsOfTheTreasuryStartWith2026(t *testing.T) {
	app, ctx := custodyChain(t)
	day, err := treasuryYearsFrom{}.GenesisDay(ctx)
	require.NoError(t, err)
	require.Equal(t, "2026-01-01", time.Unix(int64(day)*86_400, 0).UTC().Format(time.DateOnly))
	require.NoError(t, app.HubKeeper.CheckEconomicsWiring())
}

// The program must not know any message of a module that is left out.
func TestTheModulesLeftOutHaveNoMessages(t *testing.T) {
	app := newTestApp(t)
	known := app.interfaceRegistry.ListImplementations(sdk.MsgInterfaceProtoName)
	require.Contains(t, known, "/custody.v1.MsgCustodyTransfer")
	for _, typeURL := range known {
		for _, module := range modulesLeftOut {
			require.False(t, strings.HasPrefix(typeURL, "/"+module+"."), typeURL)
		}
	}
	for _, module := range modulesLeftOut {
		require.NotContains(t, app.ModuleManager.Modules, module)
		require.Nil(t, app.GetKey(module), module)
	}
}

// The service of x/custody registers as a whole. The router has to refuse the messages
// that belong to modules this chain does not have.
func TestTheClosedCustodyMessagesAreNotRouted(t *testing.T) {
	app, ctx := custodyChain(t)
	member := testAccount(1).String()
	for _, msg := range []sdk.Msg{
		&custodytypes.MsgCustodyAllocateBootstrap{MemberAddress: member, CustodyId: 1}, &custodytypes.MsgCustodyRecallBootstrap{MemberAddress: member, CustodyId: 1},
		&custodytypes.MsgCustodyClaimVested{MemberAddress: member, CustodyId: 1}, &custodytypes.MsgCustodyBeneficiary{MemberAddress: member, CustodyId: 1},
		&custodytypes.MsgCustodyBuilderPayee{MemberAddress: member, CustodyId: 1}, &custodytypes.MsgCustodyExpediteUpgrade{MemberAddress: member, CustodyId: 1},
	} {
		_, err := app.MsgServiceRouter().Handler(msg)(ctx, msg)
		require.ErrorContains(t, err, sdk.MsgTypeURL(msg)+" is disabled")
	}
	open := &custodytypes.MsgCustodyTransfer{MemberAddress: member, CustodyId: 1}
	_, err := app.MsgServiceRouter().Handler(open)(ctx, open)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "is disabled")
}
