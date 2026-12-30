package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	sdkmath "cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

func TestTxPolicyKnowsItsMessages(t *testing.T) {
	application := feeExemptApp(t, newFeeExemptKey(1), newFeeExemptKey(2), newFeeExemptKey(3), newFeeExemptKey(4))
	for url := range txPolicyQuotas {
		_, err := application.InterfaceRegistry().Resolve(url)
		require.NoError(t, err, url)
	}
	for _, url := range slices.Concat(hubtypes.NodeDutyMsgTypeURLs, hubtypes.GatewayDutyMsgTypeURLs, hubtypes.ValidatorDutyMsgTypeURLs) {
		_, err := application.InterfaceRegistry().Resolve(url)
		require.NoError(t, err, url)
	}
	// Whatever was free before the policy is a duty or has an allowance.
	for url := range v1FeeExemptRoles {
		require.True(t, isDutyMsg(url) || txPolicyQuotas[url] != 0, url)
	}
}

// A validator has no tokens that are free when an emergency comes, so its consent needs
// no fee, once.
func TestAConsentToAnEmergencyUpgradeNeedsNoFee(t *testing.T) {
	validator, other := newFeeExemptKey(0x51), newFeeExemptKey(0x53)
	application := feeExemptApp(t, validator, newFeeExemptKey(0x52), other, newFeeExemptKey(0x54))
	ctx := application.NewContextLegacy(true, cmtproto.Header{Height: application.LastBlockHeight() + 1, ChainID: SimAppChainID})
	require.NoError(t, application.HubKeeper.TxPolicyRecord.Set(ctx, hubtypes.TxPolicyState{Version: 1, Params: hubtypes.RecommendedTxPolicyParams()}))
	hash := strings.Repeat("ab", 32)
	set := func(signed bool) {
		signer := timelocktypes.EmergencySignerV1{ValidatorAddress: validator.addr.String(), Signed: signed}
		if signed {
			signer.TimesSigned = 1
		}
		require.NoError(t, application.TimelockKeeper.Emergency.Set(ctx, timelocktypes.EmergencyLaneState{NextId: 2, Latest: &timelocktypes.EmergencyUpgrade{
			Id: 1, ContentHash: hash, Status: timelocktypes.EmergencyStatus_EMERGENCY_STATUS_SIGNING, Signers: []timelocktypes.EmergencySignerV1{signer},
		}}))
	}
	send := func(key feeExemptKey) error {
		cacheCtx, _ := ctx.CacheContext()
		msg := &timelocktypes.MsgSignEmergencyUpgrade{ValidatorAddress: key.addr.String(), EmergencyId: 1, ContentHash: hash}
		_, err := application.AnteHandler()(cacheCtx, signFeeExemptTx(t, application, cacheCtx, key, nil, 300_000, msg), false)
		return err
	}
	set(false)
	require.NoError(t, send(validator))
	require.ErrorIs(t, send(other), sdkerrors.ErrInsufficientFee)
	set(true)
	require.ErrorIs(t, send(validator), sdkerrors.ErrInsufficientFee, "it agreed already")
}

func TestTxPolicyThroughTheAppAnteHandler(t *testing.T) {
	verifier, worker, stranger, gateway := newFeeExemptKey(0x51), newFeeExemptKey(0x52), newFeeExemptKey(0x53), newFeeExemptKey(0x54)
	application := feeExemptApp(t, verifier, worker, stranger, gateway)
	check := application.NewContextLegacy(true, cmtproto.Header{Height: application.LastBlockHeight() + 1, ChainID: SimAppChainID})
	seedFeeExemptBuilder(t, application, check, gateway)
	params := hubtypes.RecommendedTxPolicyParams()
	set := func() {
		require.NoError(t, application.HubKeeper.TxPolicyRecord.Set(check, hubtypes.TxPolicyState{Version: 1, Params: params}))
	}
	set()
	denom := application.HubKeeper.GetHubParams(check).BusinessDenom
	ante := application.AnteHandler()
	deliver := check.WithIsCheckTx(false).WithExecMode(sdk.ExecModeFinalize)
	const gas = 300_000
	fee := func(amount int64) sdk.Coins { return sdk.NewCoins(sdk.NewInt64Coin(denom, amount)) }
	run := func(ctx sdk.Context, key feeExemptKey, paid sdk.Coins, gas uint64, msgs ...sdk.Msg) (sdk.Context, error) {
		cacheCtx, _ := ctx.CacheContext()
		return ante(cacheCtx, signFeeExemptTx(t, application, cacheCtx, key, paid, gas, msgs...), false)
	}
	send := func(key feeExemptKey) sdk.Msg {
		return &banktypes.MsgSend{FromAddress: key.addr.String(), ToAddress: worker.addr.String(), Amount: fee(1)}
	}
	heartbeat := &tasktypes.MsgBuilderHeartbeat{BuilderAddress: gateway.addr.String(), ClientHeight: 1}
	record := &tasktypes.MsgRecordDispatch{SubmitterAddress: gateway.addr.String()}
	skip := func(key feeExemptKey) sdk.Msg {
		return &tasktypes.MsgChallengeDispatchSkip{ChallengerAddress: key.addr.String()}
	}

	for name, ctx := range map[string]sdk.Context{"mempool": check, "block": deliver} {
		t.Run(name, func(t *testing.T) {
			_, err := run(ctx, stranger, nil, gas, send(stranger))
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
			require.ErrorContains(t, err, "required: 1500"+denom)
			_, err = run(ctx, stranger, fee(1_499), gas, send(stranger))
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
			_, err = run(ctx, stranger, sdk.NewCoins(sdk.NewInt64Coin("uother", 1_000_000)), gas, send(stranger))
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
			_, err = run(ctx, stranger, append(fee(2_000), sdk.NewInt64Coin("zother", 1)), gas, send(stranger))
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
			_, err = run(ctx, stranger, fee(1_500), gas, send(stranger))
			require.NoError(t, err)
			_, err = run(ctx, stranger, fee(1_000_000), params.MaxOrdinaryTxGas+1, send(stranger))
			require.ErrorIs(t, err, sdkerrors.ErrInvalidGasLimit)
			_, err = run(ctx.WithTxBytes(make([]byte, params.MaxOrdinaryTxBytes+1)), stranger, fee(100_000), params.MaxOrdinaryTxGas, send(stranger))
			require.ErrorIs(t, err, sdkerrors.ErrTxTooLarge)

			_, err = run(ctx, gateway, nil, gas, heartbeat, heartbeat)
			require.NoError(t, err)
			_, err = run(ctx, gateway, fee(1), gas, heartbeat)
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee, "a fee that is too low is not the same as none")
			_, err = run(ctx, gateway, nil, gas, heartbeat, send(gateway))
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
			_, err = run(ctx, gateway, nil, params.MaxExemptTxGasGateway+1, heartbeat)
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
			_, err = run(ctx, verifier, nil, gas, &tasktypes.MsgBuilderHeartbeat{BuilderAddress: verifier.addr.String(), ClientHeight: 1})
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee, "another role")
			_, err = run(ctx, verifier, nil, gas, &tasktypes.MsgSubmitVerifyCommit{SubmitterAddress: verifier.addr.String()})
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee, "nothing to commit to")

			_, err = run(ctx, verifier, nil, gas, skip(verifier))
			require.NoError(t, err)
			_, err = run(ctx, stranger, nil, gas, skip(stranger))
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee, "no bond")
			_, err = run(ctx, worker, nil, gas, unfoundedClaim(worker))
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee, "nothing to claim")
			_, err = run(ctx, verifier, nil, params.MaxChallengeTxGas, skip(verifier), skip(verifier))
			require.NoError(t, err)
		})
	}

	t.Run("the policy closes a message type", func(t *testing.T) {
		params.DisabledExemptTypeUrls = []string{"/task.v1.MsgBuilderHeartbeat"}
		set()
		_, err := run(check, gateway, nil, gas, heartbeat)
		require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
		_, err = run(check, gateway, fee(1_500), gas, heartbeat)
		require.NoError(t, err)
		params.DisabledExemptTypeUrls = nil
		set()
	})

	t.Run("an empty allowance leaves the reserve", func(t *testing.T) {
		ctx, _ := check.CacheContext()
		ctx = ctx.WithIsCheckTx(false).WithExecMode(sdk.ExecModeFinalize)
		send := func(ctx sdk.Context, gas uint64, msg sdk.Msg) error {
			cacheCtx, write := ctx.CacheContext()
			_, err := ante(cacheCtx, signFeeExemptTx(t, application, cacheCtx, gateway, nil, gas, msg), false)
			if err == nil {
				write()
			}
			return err
		}
		for used := uint64(0); used+params.MaxExemptTxGasGateway <= params.GatewayQuotaGas; used += params.MaxExemptTxGasGateway {
			require.NoError(t, send(ctx, params.MaxExemptTxGasGateway, heartbeat))
		}
		require.ErrorIs(t, send(ctx, params.MaxExemptTxGasGateway, heartbeat), sdkerrors.ErrInsufficientFee)
		require.NoError(t, send(ctx, params.MaxExemptTxGasGateway, record))
		require.ErrorIs(t, send(ctx, params.MaxExemptTxGasGateway, record), sdkerrors.ErrInsufficientFee)
		later := ctx.WithBlockHeight(ctx.BlockHeight() + int64(params.GatewayReserveIntervalBlocks))
		require.NoError(t, send(later, params.MaxExemptTxGasGateway, record))
	})

	t.Run("a simulation uses the gas of the block", func(t *testing.T) {
		for _, msg := range []sdk.Msg{heartbeat, record} {
			tx := signFeeExemptTx(t, application, check, gateway, nil, gas, msg)
			// The policy's own share: the SDK's signature gas differs between the modes.
			share := func(ctx sdk.Context, simulate bool) uint64 {
				var used [2]uint64
				for i, state := range []hubtypes.TxPolicyState{{Version: 1, Params: params}, {Version: 2}} {
					cacheCtx, _ := ctx.CacheContext()
					require.NoError(t, application.HubKeeper.TxPolicyRecord.Set(cacheCtx, state))
					out, err := ante(cacheCtx, tx, simulate)
					require.NoError(t, err)
					used[i] = out.GasMeter().GasConsumed()
				}
				return used[0] - used[1]
			}
			require.Equal(t, share(deliver, false), share(check, true))
			require.Equal(t, share(deliver, false), share(check, false))
		}
	})
}

// unfoundedClaim names an acceptance nobody signed.
func unfoundedClaim(key feeExemptKey) sdk.Msg {
	return &tasktypes.MsgClaimDispatchCompensation{SubmitterAddress: key.addr.String(), Order: &tasktypes.SignedOrderV2{},
		Ticket: &tasktypes.DispatchTicketV1{}, Accept: &tasktypes.DispatchAcceptV1{Member: &tasktypes.CandidateMemberRefV1{OperatorAddress: key.addr.String()}}}
}

type claimsDue struct {
	txPolicyTask
	due bool
}

func (c claimsDue) DispatchClaimDue(context.Context, *tasktypes.MsgClaimDispatchCompensation) bool {
	return c.due
}

func (c claimsDue) WorkerServicePauseDue(context.Context, *tasktypes.MsgSetWorkerServicePause) bool {
	return c.due
}

// Even claims that are all due are bounded: each takes the gas it requests from the
// node's allowance, none is returned, and one below minFreeClaimGas needs a fee.
func TestTheAllowanceBoundsFreeCompensationClaims(t *testing.T) {
	worker := newFeeExemptKey(0x52)
	application := feeExemptApp(t, newFeeExemptKey(0x51), worker, newFeeExemptKey(0x53), newFeeExemptKey(0x54))
	params := hubtypes.RecommendedTxPolicyParams()
	ctx := application.NewContextLegacy(true, cmtproto.Header{Height: application.LastBlockHeight() + 1, ChainID: SimAppChainID}).WithIsCheckTx(false).WithExecMode(sdk.ExecModeFinalize)
	require.NoError(t, application.HubKeeper.TxPolicyRecord.Set(ctx, hubtypes.TxPolicyState{Version: 1, Params: params}))
	state := &claimsDue{txPolicyTask: application.txPolicy.task, due: true}
	application.txPolicy.task = state
	send := func(ctx sdk.Context, gas uint64) error {
		cacheCtx, write := ctx.CacheContext()
		_, err := application.AnteHandler()(cacheCtx, signFeeExemptTx(t, application, cacheCtx, worker, nil, gas, unfoundedClaim(worker)), false)
		if err == nil {
			write()
		}
		return err
	}
	admitted := func(ctx sdk.Context) (n uint64) {
		for send(ctx, minFreeClaimGas) == nil {
			n++
		}
		return n
	}
	require.ErrorIs(t, send(ctx, minFreeClaimGas-1), sdkerrors.ErrInsufficientFee)
	state.due = false
	require.ErrorIs(t, send(ctx, 300_000), sdkerrors.ErrInsufficientFee)
	state.due = true
	most := params.ChallengeQuotaGas / minFreeClaimGas
	require.Equal(t, uint64(400), most)
	require.Equal(t, most, admitted(ctx), "a refused claim takes nothing from the allowance")
	later := ctx.WithBlockHeight(ctx.BlockHeight() + int64(params.ChallengeQuotaRefillBlocks))
	require.Equal(t, most, admitted(later), "the allowance refills once in that many blocks")
}

func TestTxPolicyOffIsTheOldPath(t *testing.T) {
	verifier, worker, stranger, gateway := newFeeExemptKey(0x51), newFeeExemptKey(0x52), newFeeExemptKey(0x53), newFeeExemptKey(0x54)
	application := feeExemptApp(t, verifier, worker, stranger, gateway)
	check := application.NewContextLegacy(true, cmtproto.Header{Height: application.LastBlockHeight() + 1, ChainID: SimAppChainID})
	seedFeeExemptBuilder(t, application, check, gateway)
	price := sdk.NewDecCoins(sdk.NewDecCoinFromDec(application.HubKeeper.GetHubParams(check).BusinessDenom, sdkmath.LegacyMustNewDecFromStr("0.005")))
	for _, tx := range []sdk.Tx{
		signFeeExemptTx(t, application, check, gateway, nil, 300_000, &tasktypes.MsgBuilderHeartbeat{BuilderAddress: gateway.addr.String()}),
		signFeeExemptTx(t, application, check, verifier, nil, 300_000, &tasktypes.MsgSubmitVerifyCommit{SubmitterAddress: verifier.addr.String()}),
		signFeeExemptTx(t, application, check, stranger, nil, 300_000, &banktypes.MsgSend{FromAddress: stranger.addr.String(), ToAddress: worker.addr.String()}),
	} {
		for _, ctx := range []sdk.Context{check.WithMinGasPrices(price), check.WithIsCheckTx(false).WithExecMode(sdk.ExecModeFinalize)} {
			result := func(decorator sdk.AnteDecorator) (uint64, string, sdk.DecCoins) {
				metered := ctx.WithGasMeter(storetypes.NewGasMeter(300_000))
				var seen sdk.DecCoins
				_, err := decorator.AnteHandle(metered, tx, false, func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) {
					seen = ctx.MinGasPrices()
					return ctx, nil
				})
				require.NoError(t, err)
				return metered.GasMeter().GasConsumed(), "", seen
			}
			oldGas, _, oldPrice := result(application.v1FeeExemption)
			newGas, _, newPrice := result(application.txPolicy)
			require.Equal(t, oldGas, newGas)
			require.Equal(t, oldPrice, newPrice)
		}
	}
}

type refundHub struct {
	txPolicyHub
	refunds []uint64
	fail    error
}

func (h *refundHub) RefundProtocolQuota(_ context.Context, _ hubtypes.TxPolicyParamsV1, _ hubtypes.ProtocolQuotaBucketKind, _ string, gas uint64) error {
	h.refunds = append(h.refunds, gas)
	return h.fail
}

func TestTxPolicyReturnsTheUnusedAllowance(t *testing.T) {
	for name, tc := range map[string]struct {
		outcome    shared.TxOutcome
		used, want uint64
		msgs       int
	}{
		"all applied, all used":        {shared.TxOutcome{Messages: 1, Applied: 4, Total: 4}, 900, 1_000, 1},
		"asked for much more":          {shared.TxOutcome{Messages: 1, Applied: 1, Total: 1}, 100, 150, 1},
		"half applied":                 {shared.TxOutcome{Messages: 1, Applied: 1, Total: 2}, 900, 500, 1},
		"nothing changed":              {shared.TxOutcome{Messages: 1, Total: 2}, 900, 0, 1},
		"nobody reported":              {shared.TxOutcome{}, 900, 0, 1},
		"one of two messages reported": {shared.TxOutcome{Messages: 1, Applied: 1, Total: 1}, 900, 500, 2},
	} {
		charge := quotaCharge{gas: 1_000, outcome: tc.outcome}
		require.Equal(t, tc.want, charge.refund(tc.used, tc.msgs), name)
	}

	application := feeExemptApp(t, newFeeExemptKey(1), newFeeExemptKey(2), newFeeExemptKey(3), newFeeExemptKey(4))
	ctx := application.NewUncachedContext(false, cmtproto.Header{Height: 2, ChainID: SimAppChainID}).WithExecMode(sdk.ExecModeFinalize)
	hub := &refundHub{}
	application.txPolicy.hub = hub
	tx := feeExemptTestTx{msgs: []sdk.Msg{&tasktypes.MsgRecordDispatch{}}}
	charged := ctx.WithValue(quotaChargeKey{}, &quotaCharge{gas: 1_000, outcome: shared.TxOutcome{Messages: 1, Applied: 1, Total: 1}}).WithGasMeter(storetypes.NewGasMeter(1_000))
	charged.GasMeter().ConsumeGas(1_000, "messages")
	after := func(ctx sdk.Context, simulate, success bool) {
		application.txPolicy.settleAfter(ctx, tx, simulate, success)
	}
	after(charged, false, true)
	require.Equal(t, []uint64{1_000}, hub.refunds)
	require.Equal(t, uint64(1_000), charged.GasMeter().GasConsumed(), "settling costs no gas")
	after(charged, false, false)
	after(charged, true, true)
	after(charged.WithExecMode(sdk.ExecModeCheck), false, true)
	after(ctx, false, true)
	require.Len(t, hub.refunds, 1)
	hub.fail = errors.New("store")
	after(charged, false, true)
}

// urgentAbove treats the proposals above a number as urgent, each for the custody
// account of its last digit.
type urgentAbove uint64

func (urgentAbove) SentByOperator(context.Context, sdk.Msg) bool { return true }

func (u urgentAbove) UrgentFor(_ context.Context, msg sdk.Msg) (uint64, uint32, bool) {
	approve, ok := msg.(*custodytypes.MsgCustodyApprove)
	return approve.GetProposalId() % 10, 2, ok && approve.ProposalId > uint64(u)
}

func TestUrgentCustodyOperationsHaveTheirOwnAllowance(t *testing.T) {
	member, other := newFeeExemptKey(0x51), newFeeExemptKey(0x52)
	application := feeExemptApp(t, member, other, newFeeExemptKey(0x53), newFeeExemptKey(0x54))
	ctx := application.NewUncachedContext(false, cmtproto.Header{Height: application.LastBlockHeight() + 1, ChainID: SimAppChainID}).WithExecMode(sdk.ExecModeFinalize)
	params := hubtypes.RecommendedTxPolicyParams()
	require.NoError(t, application.HubKeeper.TxPolicyRecord.Set(ctx, hubtypes.TxPolicyState{Version: 1, Params: params}))
	application.txPolicy.custody = urgentAbove(100)
	send := func(key feeExemptKey, proposals ...uint64) error {
		var msgs []sdk.Msg
		for _, id := range proposals {
			msgs = append(msgs, &custodytypes.MsgCustodyApprove{MemberAddress: key.addr.String(), ProposalId: id})
		}
		cacheCtx, write := ctx.CacheContext()
		_, err := application.AnteHandler()(cacheCtx, signFeeExemptTx(t, application, cacheCtx, key, nil, params.MaxCustodyTxGas, msgs...), false)
		if err == nil {
			write()
		}
		return err
	}
	full := int(params.CustodyQuotaGas / params.MaxCustodyTxGas)
	for range full {
		require.NoError(t, send(member, 1))
	}
	require.ErrorIs(t, send(member, 1), sdkerrors.ErrInsufficientFee)
	require.ErrorIs(t, send(member, 101, 1), sdkerrors.ErrInsufficientFee, "not all urgent")
	require.ErrorIs(t, send(member, 101, 102), sdkerrors.ErrInsufficientFee, "of two accounts")
	require.NoError(t, send(member, 101, 111))
	for range full - 1 {
		require.NoError(t, send(member, 101))
	}
	require.ErrorIs(t, send(member, 101), sdkerrors.ErrInsufficientFee)
	require.NoError(t, send(other, 101), "another member has an allowance too")
}

// The messages of a custody member are listed once. One that is missing there would
// need a fee from an account that may hold nothing.
func TestEveryCustodyMessageIsSentWithoutAFee(t *testing.T) {
	application := newTestApp(t)
	var messages []string
	for _, url := range application.InterfaceRegistry().ListImplementations(sdk.MsgInterfaceProtoName) {
		// A message that is refused is not worth a free place.
		if strings.HasPrefix(url, "/custody.v1.") && !closedCustodyTypeURLs[url] {
			messages = append(messages, url)
		}
	}
	slices.Sort(messages)
	require.Equal(t, messages, hubtypes.CustodyFeeBypassTypeURLs)
	for _, url := range messages {
		require.Equal(t, custodyQuota, txPolicyQuotas[url], url)
		require.Equal(t, v1FeeRoleCustody, v1FeeExemptRoles[url], url)
	}
}
