package app

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/log"
	storetypes "cosmossdk.io/store/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/internal/blockstep"
)

// x/gov must hold the router that keeps failure reasons short; a binding that
// does not match is not an error in depinject, so the wiring is checked here.
func TestGovReceivesTheGovernedMessageRouter(t *testing.T) {
	app := bootAppMinimal(t)
	require.Equal(t, reflect.TypeOf(GovernedGovMessageRouter{}),
		dynamicFieldType(t, reflect.ValueOf(app.GovKeeper), "router"))
}

func TestGovernanceFailureTextHoldsNoSourcePosition(t *testing.T) {
	app := bootAppMinimal(t)
	ctx := app.NewUncachedContext(false, cmtproto.Header{Height: 1, Time: time.Unix(1_700_000_000, 0).UTC()})
	notContent, err := codectypes.NewAnyWithValue(&govv1.MsgVote{})
	require.NoError(t, err)
	msg := &govv1.MsgExecLegacyContent{Content: notContent, Authority: app.GovKeeper.GetAuthority()}

	_, raw := app.MsgServiceRouter().Handler(msg)(ctx, msg)
	require.Error(t, raw)
	require.Regexp(t, sourcePosition, raw.Error(), "the input no longer covers this case")

	_, got := app.GovKeeper.Router().Handler(msg)(ctx, msg)
	require.EqualError(t, got, "invalid proposal content (gov code 5); the node log has the details")
	require.ErrorIs(t, got, govtypes.ErrInvalidProposalContent)
}

func TestStableFailureText(t *testing.T) {
	registered := errorsmod.Wrap(sdkerrors.ErrInvalidRequest, "detail")
	summary := "invalid request (sdk code 18); the node log has the details"
	run := func(result error) error {
		_, err := stableFailureText(func(sdk.Context, sdk.Msg) (*sdk.Result, error) { return nil, result })(sdk.Context{}, nil)
		return err
	}

	require.NoError(t, run(nil))
	for name, plain := range map[string]error{
		"registered": registered,
		"plain":      errors.New("target already registered"),
	} {
		require.Equal(t, plain, run(plain), "%s: a text without a position stays as it is", name)
	}
	for name, positioned := range map[string]error{
		"wrapped by fmt":  fmt.Errorf("outer: %w", registered),
		"printed whole":   errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "%+v", registered),
		"path with marks": errorsmod.Wrap(sdkerrors.ErrInvalidRequest, "x [/a b]/[c/main.go:7]"),
	} {
		err := run(positioned)
		require.EqualError(t, err, summary, name)
		for _, verb := range []string{"%v", "%+v", "%s"} {
			require.Equal(t, summary, fmt.Sprintf(verb, err), "%s %s", name, verb)
		}
		require.ErrorIs(t, err, sdkerrors.ErrInvalidRequest)
		_, wantCode, _ := errorsmod.ABCIInfo(positioned, false)
		_, code, _ := errorsmod.ABCIInfo(err, false)
		require.Equal(t, wantCode, code, name)
	}
	require.EqualError(t, run(errors.New("x main.go:7")), "message failed; the node log has the details")
}

func TestStableFailureTextOfAPanic(t *testing.T) {
	call := func(value any) func() {
		return func() {
			_, _ = stableFailureText(func(sdk.Context, sdk.Msg) (*sdk.Result, error) { panic(value) })(sdk.Context{}, nil)
		}
	}
	outOfGas := storetypes.ErrorOutOfGas{Descriptor: "read"}
	require.PanicsWithValue(t, outOfGas, call(outOfGas))
	require.PanicsWithValue(t, "plain", call("plain"))
	require.PanicsWithValue(t, "message failed; the node log has the details", call("x main.go:7"))
	require.PanicsWithError(t, "invalid request (sdk code 18); the node log has the details",
		call(errorsmod.Wrap(sdkerrors.ErrInvalidRequest, "detail")))

	// What stops the node without this router stops it with the router too.
	fault := errors.New("read x.go:7")
	inBlock := func(value any) func() {
		return func() {
			_ = blockstep.Call(sdk.Context{}.WithLogger(log.NewNopLogger()), func(context.Context) error { call(value)(); return nil })
		}
	}
	require.PanicsWithError(t, "message failed; the node log has the details", inBlock(fault))
	require.NotPanics(t, inBlock("x main.go:7"))
}

func TestGovernedRouterKeepsUnroutableMessagesNil(t *testing.T) {
	router := ProvideGovernedGovMessageRouter(baseapp.NewMsgServiceRouter())
	require.Nil(t, router.HandlerByTypeURL("/no.such.Msg"))
}
