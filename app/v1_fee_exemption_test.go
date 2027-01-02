package app

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"cosmossdk.io/log"
	sdkmath "cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	addresscodec "github.com/cosmos/cosmos-sdk/codec/address"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
	protov2 "google.golang.org/protobuf/proto"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// ---- fakes ----

type feeExemptTestTx struct {
	msgs    []sdk.Msg
	gas     uint64
	fee     sdk.Coins
	signers [][]byte
	granter []byte
}

func (t feeExemptTestTx) GetMsgs() []sdk.Msg                              { return t.msgs }
func (t feeExemptTestTx) GetMsgsV2() ([]protov2.Message, error)           { return nil, nil }
func (t feeExemptTestTx) GetGas() uint64                                  { return t.gas }
func (t feeExemptTestTx) GetFee() sdk.Coins                               { return t.fee }
func (t feeExemptTestTx) FeeGranter() []byte                              { return t.granter }
func (t feeExemptTestTx) GetSigners() ([][]byte, error)                   { return t.signers, nil }
func (t feeExemptTestTx) GetPubKeys() ([]cryptotypes.PubKey, error)       { return nil, nil }
func (t feeExemptTestTx) GetSignaturesV2() ([]signing.SignatureV2, error) { return nil, nil }
func (t feeExemptTestTx) FeePayer() []byte {
	if len(t.signers) == 0 {
		return nil
	}
	return t.signers[0]
}

// readGas is what one fake store read costs, so the tests can see that the
// decorator's reads are metered identically in every mode.
const feeExemptTestReadGas = 1_000

type feeExemptTestHub struct {
	listed []string
	maxGas uint64
	roles  map[string]hubtypes.ServiceRoleLockV1
}

func (h *feeExemptTestHub) V1FeeBypassParams(ctx context.Context) ([]string, uint64, error) {
	sdk.UnwrapSDKContext(ctx).GasMeter().ConsumeGas(feeExemptTestReadGas, "params")
	return h.listed, h.maxGas, nil
}

func (h *feeExemptTestHub) V1FeeExemptCortexRole(ctx context.Context, serviceAddress string) (hubtypes.ServiceRoleLockV1, bool) {
	sdk.UnwrapSDKContext(ctx).GasMeter().ConsumeGas(feeExemptTestReadGas, "cortex role")
	role, ok := h.roles[serviceAddress]
	return role, ok
}

// ModelSupportRenewalDue: the test takes a message with one confirmation for a renewal that is due.
func (h *feeExemptTestHub) ModelSupportRenewalDue(_ context.Context, msg *hubtypes.MsgBatchConfirmModelSupport) bool {
	return len(msg.Confirmations) == 1
}

// ModelSupportWithdrawalDue: the test takes a withdrawal that names a model for one that is due.
func (h *feeExemptTestHub) ModelSupportWithdrawalDue(_ context.Context, _ hubtypes.TaskSafetyWindowProvider, msg *hubtypes.MsgWithdrawModelSupport) bool {
	return len(msg.ModelId) != 0
}

func (h *feeExemptTestHub) VerifierReactivationDue(context.Context, hubtypes.TaskSafetyWindowProvider, *hubtypes.MsgReactivateVerifier) bool {
	return true
}

type feeExemptTestBuilders map[string]bool

func (b feeExemptTestBuilders) GetTaskSafetyWindows(context.Context) (hubtypes.TaskSafetyWindows, error) {
	return hubtypes.TaskSafetyWindows{}, nil
}

func (b feeExemptTestBuilders) IsActiveTaskBuilderService(ctx context.Context, submitter string) bool {
	sdk.UnwrapSDKContext(ctx).GasMeter().ConsumeGas(feeExemptTestReadGas, "builder")
	return b[submitter]
}

// DispatchClaimDue: the test takes a claim with a ticket for one that is due.
func (b feeExemptTestBuilders) DispatchClaimDue(_ context.Context, msg *tasktypes.MsgClaimDispatchCompensation) bool {
	return msg.Ticket != nil
}

// WorkerServicePauseDue: every Worker of the test is in service.
func (b feeExemptTestBuilders) WorkerServicePauseDue(_ context.Context, msg *tasktypes.MsgSetWorkerServicePause) bool {
	return msg.Paused
}

// feeExemptTestCustody are the signers of custody accounts. A review is urgent for
// the account it names, whose threshold is 3.
type feeExemptTestCustody map[string]bool

func (c feeExemptTestCustody) UrgentFor(ctx context.Context, msg sdk.Msg) (uint64, uint32, bool) {
	sdk.UnwrapSDKContext(ctx).GasMeter().ConsumeGas(feeExemptTestReadGas, "urgent")
	if review, ok := msg.(*custodytypes.MsgCustodyReviewPenalties); ok {
		return review.CustodyId, 3, true
	}
	return 0, 0, false
}

func (c feeExemptTestCustody) IsCustodySigner(ctx context.Context, address string) (bool, error) {
	sdk.UnwrapSDKContext(ctx).GasMeter().ConsumeGas(feeExemptTestReadGas, "custody")
	return c[address], nil
}

const feeExemptTestDenom = "uusdc"

var feeExemptTestCodec = addresscodec.NewBech32Codec("trueopen")

func feeExemptTestAddr(t *testing.T, b byte) ([]byte, string) {
	t.Helper()
	raw := make([]byte, 20)
	for i := range raw {
		raw[i] = b
	}
	s, err := feeExemptTestCodec.BytesToString(raw)
	require.NoError(t, err)
	return raw, s
}

type feeExemptFixture struct {
	t        *testing.T
	hub      *feeExemptTestHub
	builders feeExemptTestBuilders
	dec      *v1FeeExemptionDecorator
	verifier []byte
	worker   []byte
	builder  []byte
	stranger []byte
}

func newFeeExemptFixture(t *testing.T) *feeExemptFixture {
	verifierRaw, verifier := feeExemptTestAddr(t, 0x11)
	workerRaw, worker := feeExemptTestAddr(t, 0x22)
	builderRaw, builder := feeExemptTestAddr(t, 0x33)
	strangerRaw, _ := feeExemptTestAddr(t, 0x44)
	hub := &feeExemptTestHub{
		listed: hubtypes.DefaultHubParams().WithV1FeeBypassRecommended().Phase0.FeeBypassTypeUrls,
		maxGas: hubtypes.RecommendedV1MaxBypassGasPerBlock,
		roles: map[string]hubtypes.ServiceRoleLockV1{
			verifier: hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER,
			worker:   hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_UNSPECIFIED,
		},
	}
	builders := feeExemptTestBuilders{builder: true}
	return &feeExemptFixture{
		t: t, hub: hub, builders: builders,
		dec:      newV1FeeExemptionDecorator(hub, builders, feeExemptTestCustody{}, feeExemptTestCodec, recommendedV1FeeExemptionLimits()),
		verifier: verifierRaw, worker: workerRaw, builder: builderRaw, stranger: strangerRaw,
	}
}

// ctx is a CheckTx context at height with this node's minimum gas price.
func (f *feeExemptFixture) ctx(height int64, price string) sdk.Context {
	ctx := sdk.NewContext(nil, cmtproto.Header{Height: height}, true, log.NewNopLogger()).
		WithGasMeter(storetypes.NewGasMeter(100_000_000))
	if price != "" {
		ctx = ctx.WithMinGasPrices(sdk.NewDecCoins(sdk.NewDecCoinFromDec(feeExemptTestDenom, sdkmath.LegacyMustNewDecFromStr(price))))
	}
	return ctx
}

// sdkFeeCheck is the SDK's validator min-gas-price rule (checkTxFeeWithValidatorMinGasPrices).
func sdkFeeCheck(ctx sdk.Context, tx sdk.Tx, simulate bool) (sdk.Context, error) {
	feeTx := tx.(sdk.FeeTx)
	if !ctx.IsCheckTx() || simulate {
		return ctx, nil
	}
	min := ctx.MinGasPrices()
	if min.IsZero() {
		return ctx, nil
	}
	gas := sdkmath.LegacyNewDec(int64(feeTx.GetGas()))
	required := make(sdk.Coins, 0, len(min))
	for _, p := range min {
		required = append(required, sdk.NewCoin(p.Denom, p.Amount.Mul(gas).Ceil().RoundInt()))
	}
	if !feeTx.GetFee().IsAnyGTE(required) {
		return ctx, sdkerrors.ErrInsufficientFee.Wrapf("got: %s required: %s", feeTx.GetFee(), required)
	}
	return ctx, nil
}

func (f *feeExemptFixture) run(ctx sdk.Context, tx sdk.Tx, simulate bool) error {
	_, err := f.dec.AnteHandle(ctx, tx, simulate, func(ctx sdk.Context, tx sdk.Tx, simulate bool) (sdk.Context, error) {
		if ctx, err := sdkFeeCheck(ctx, tx, simulate); err != nil {
			return ctx, err
		}
		pool := newTxPolicyPool(nil, nil, nil) // no limit here
		return upkeepDecorator{pool: pool}.AnteHandle(ctx, tx, simulate, func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) { return ctx, nil })
	})
	return err
}

func commitMsg(t *testing.T, signer []byte) sdk.Msg {
	s, err := feeExemptTestCodec.BytesToString(signer)
	require.NoError(t, err)
	return &tasktypes.MsgSubmitVerifyCommit{SubmitterAddress: s}
}

func materialMsg(t *testing.T, signer []byte) sdk.Msg {
	s, err := feeExemptTestCodec.BytesToString(signer)
	require.NoError(t, err)
	return &tasktypes.MsgSubmitSignedMaterialReceipt{SubmitterAddress: s}
}

func recordMsg(t *testing.T, signer []byte) sdk.Msg {
	s, err := feeExemptTestCodec.BytesToString(signer)
	require.NoError(t, err)
	return &tasktypes.MsgRecordDispatch{SubmitterAddress: s}
}

func sendMsg(t *testing.T, signer []byte) sdk.Msg {
	s, err := feeExemptTestCodec.BytesToString(signer)
	require.NoError(t, err)
	return &banktypes.MsgSend{FromAddress: s, ToAddress: s, Amount: sdk.NewCoins(sdk.NewInt64Coin(feeExemptTestDenom, 1))}
}

func zeroFeeTx(signer []byte, gas uint64, msgs ...sdk.Msg) feeExemptTestTx {
	return feeExemptTestTx{msgs: msgs, gas: gas, signers: [][]byte{signer}}
}

func paidTx(signer []byte, gas uint64, price float64, msgs ...sdk.Msg) feeExemptTestTx {
	tx := zeroFeeTx(signer, gas, msgs...)
	tx.fee = sdk.NewCoins(sdk.NewInt64Coin(feeExemptTestDenom, int64(float64(gas)*price+0.999999)))
	return tx
}

// ---- tests ----

// The Recommended list is exactly the role table: every listed type has a role
// and every type with a role is listed, strictly sorted, and the defaults are
// untouched.
func TestV1FeeBypassRecommendedListMatchesRoleTable(t *testing.T) {
	require.Len(t, v1FeeExemptRoles, len(hubtypes.RecommendedV1FeeBypassTypeURLs)+len(hubtypes.CustodyFeeBypassTypeURLs))
	for _, url := range hubtypes.CustodyFeeBypassTypeURLs {
		require.Equal(t, v1FeeRoleCustody, v1FeeExemptRoles[url], url)
	}
	for i, url := range hubtypes.RecommendedV1FeeBypassTypeURLs {
		_, ok := v1FeeExemptRoles[url]
		require.Truef(t, ok, "%s has no role", url)
		if i > 0 {
			require.Less(t, hubtypes.RecommendedV1FeeBypassTypeURLs[i-1], url)
		}
	}
	def := hubtypes.DefaultHubParams()
	require.Empty(t, def.Phase0.FeeBypassTypeUrls, "Default fee_bypass_type_urls must stay empty")
	require.Equal(t, uint64(10_000_000), def.Phase0.MaxBypassGasPerBlock, "Default max_bypass_gas_per_block must not change")

	rec := def.WithV1FeeBypassRecommended()
	require.NoError(t, rec.Validate())
	require.Equal(t, hubtypes.RecommendedV1FeeBypassTypeURLs, rec.Phase0.FeeBypassTypeUrls)
	require.Equal(t, hubtypes.RecommendedV1MaxBypassGasPerBlock, rec.Phase0.MaxBypassGasPerBlock)

	// An existing entry (the bridge bootstrap message) is kept and the list stays sorted.
	def.Phase0.FeeBypassTypeUrls = []string{"/hyperlane.core.v1.MsgProcessMessage"}
	rec = def.WithV1FeeBypassRecommended()
	require.NoError(t, rec.Validate())
	require.Contains(t, rec.Phase0.FeeBypassTypeUrls, "/hyperlane.core.v1.MsgProcessMessage")
	require.Len(t, rec.Phase0.FeeBypassTypeUrls, len(hubtypes.RecommendedV1FeeBypassTypeURLs)+1)
}

func TestV1FeeExemptionProtocolTransactionsPayNothing(t *testing.T) {
	f := newFeeExemptFixture(t)
	ctx := f.ctx(10, "0.005")
	require.NoError(t, f.run(ctx, zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false), "Verifier commit")
	require.NoError(t, f.run(ctx, zeroFeeTx(f.worker, 300_000, materialMsg(t, f.worker)), false), "Worker material receipt")
	require.NoError(t, f.run(ctx, zeroFeeTx(f.builder, 2_000_000, recordMsg(t, f.builder)), false), "Builder record")
	// A Worker's compensation claim is free only while it is due, alone, and with the gas it needs.
	worker, err := feeExemptTestCodec.BytesToString(f.worker)
	require.NoError(t, err)
	due := &tasktypes.MsgClaimDispatchCompensation{SubmitterAddress: worker, Ticket: &tasktypes.DispatchTicketV1{}}
	require.NoError(t, f.run(ctx, zeroFeeTx(f.worker, 300_000, due), false))
	for name, tx := range map[string]feeExemptTestTx{
		"not due":      zeroFeeTx(f.worker, 300_000, &tasktypes.MsgClaimDispatchCompensation{SubmitterAddress: worker}),
		"two claims":   zeroFeeTx(f.worker, 300_000, due, due),
		"too few gas":  zeroFeeTx(f.worker, minFreeClaimGas-1, due),
		"another role": zeroFeeTx(f.verifier, 300_000, due),
	} {
		require.ErrorIs(t, f.run(ctx, tx, false), sdkerrors.ErrInsufficientFee, name)
	}
	// So is its request to stop or resume its orders.
	stop := &tasktypes.MsgSetWorkerServicePause{SenderAddress: worker, OperatorAddress: worker, Paused: true}
	require.NoError(t, f.run(ctx, zeroFeeTx(f.worker, 300_000, stop), false))
	for name, tx := range map[string]feeExemptTestTx{
		"changes nothing": zeroFeeTx(f.worker, 300_000, &tasktypes.MsgSetWorkerServicePause{SenderAddress: worker, OperatorAddress: worker}),
		"with a claim":    zeroFeeTx(f.worker, 300_000, stop, due),
		"too much gas":    zeroFeeTx(f.worker, maxFreePauseGas+1, stop),
		"another role":    zeroFeeTx(f.verifier, 300_000, stop),
	} {
		require.ErrorIs(t, f.run(ctx, tx, false), sdkerrors.ErrInsufficientFee, name)
	}
	// The renewal of model support is free for either role of a node.
	for _, node := range [][]byte{f.worker, f.verifier} {
		address, err := feeExemptTestCodec.BytesToString(node)
		require.NoError(t, err)
		renewal := &hubtypes.MsgBatchConfirmModelSupport{SubmitterAddress: address, Confirmations: []hubtypes.ModelSupportConfirmationV1{{SupportedModels: make([][]byte, 1)}}}
		require.NoError(t, f.run(ctx, zeroFeeTx(node, 300_000, renewal), false))
		require.NoError(t, f.run(ctx, zeroFeeTx(node, 450_000, renewal), false))
		for name, tx := range map[string]feeExemptTestTx{
			"not due":      zeroFeeTx(node, 300_000, &hubtypes.MsgBatchConfirmModelSupport{SubmitterAddress: address}),
			"two renewals": zeroFeeTx(node, 300_000, renewal, renewal),
			"too few gas":  zeroFeeTx(node, minFreeClaimGas-1, renewal),
			"too much gas": zeroFeeTx(node, 1_000_001, renewal),
			"another role": zeroFeeTx(f.builder, 300_000, renewal),
			"no role":      zeroFeeTx(f.stranger, 300_000, renewal),
		} {
			require.ErrorIs(t, f.run(ctx, tx, false), sdkerrors.ErrInsufficientFee, name)
		}
	}
	// So is the withdrawal of model support.
	for _, node := range [][]byte{f.worker, f.verifier} {
		address, err := feeExemptTestCodec.BytesToString(node)
		require.NoError(t, err)
		withdrawal := &hubtypes.MsgWithdrawModelSupport{SubmitterAddress: address, OperatorAddress: address, ModelId: make([]byte, 32)}
		require.NoError(t, f.run(ctx, zeroFeeTx(node, 300_000, withdrawal), false))
		for name, tx := range map[string]feeExemptTestTx{
			"not due":         zeroFeeTx(node, 300_000, &hubtypes.MsgWithdrawModelSupport{SubmitterAddress: address, OperatorAddress: address}),
			"two withdrawals": zeroFeeTx(node, 300_000, withdrawal, withdrawal),
			"too few gas":     zeroFeeTx(node, minFreeClaimGas-1, withdrawal),
			"too much gas":    zeroFeeTx(node, 1_000_001, withdrawal),
			"another role":    zeroFeeTx(f.builder, 300_000, withdrawal),
			"no role":         zeroFeeTx(f.stranger, 300_000, withdrawal),
		} {
			require.ErrorIs(t, f.run(ctx, tx, false), sdkerrors.ErrInsufficientFee, name)
		}
	}
	// The Worker/Builder message admits either role.
	infer := func(signer []byte) sdk.Msg {
		s, _ := feeExemptTestCodec.BytesToString(signer)
		return &tasktypes.MsgSubmitInferReceipt{SubmitterAddress: s}
	}
	require.NoError(t, f.run(ctx, zeroFeeTx(f.worker, 300_000, infer(f.worker)), false))
	require.NoError(t, f.run(ctx, zeroFeeTx(f.builder, 300_000, infer(f.builder)), false))
	require.ErrorIs(t, f.run(ctx, zeroFeeTx(f.verifier, 300_000, infer(f.verifier)), false), sdkerrors.ErrInsufficientFee)
}

func TestV1FeeExemptionRefusesWhatItDoesNotCover(t *testing.T) {
	f := newFeeExemptFixture(t)
	ctx := f.ctx(10, "0.005")
	cases := map[string]feeExemptTestTx{
		"unbonded signer":                  zeroFeeTx(f.stranger, 300_000, commitMsg(t, f.stranger)),
		"Worker sends a Verifier message":  zeroFeeTx(f.worker, 300_000, commitMsg(t, f.worker)),
		"Verifier sends a Worker message":  zeroFeeTx(f.verifier, 300_000, materialMsg(t, f.verifier)),
		"Verifier sends a Builder message": zeroFeeTx(f.verifier, 300_000, recordMsg(t, f.verifier)),
		"ordinary transfer":                zeroFeeTx(f.verifier, 100_000, sendMsg(t, f.verifier)),
		"mixed protocol + transfer":        zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier), sendMsg(t, f.verifier)),
		"Cortex gas over the cap":          zeroFeeTx(f.verifier, hubtypes.RecommendedV1FeeBypassMaxGasPerCortexTx+1, commitMsg(t, f.verifier)),
		"Builder gas over the cap":         zeroFeeTx(f.builder, hubtypes.RecommendedV1FeeBypassMaxGasPerBuilderTx+1, recordMsg(t, f.builder)),
		"zero gas":                         zeroFeeTx(f.verifier, 0, commitMsg(t, f.verifier)),
		"too many messages": zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier), commitMsg(t, f.verifier), commitMsg(t, f.verifier),
			commitMsg(t, f.verifier), commitMsg(t, f.verifier), commitMsg(t, f.verifier), commitMsg(t, f.verifier), commitMsg(t, f.verifier), commitMsg(t, f.verifier)),
	}
	granted := zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier))
	granted.granter = f.worker
	cases["fee granter"] = granted
	two := zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier), materialMsg(t, f.worker))
	two.signers = [][]byte{f.verifier, f.worker}
	cases["two signers"] = two
	for name, tx := range cases {
		require.ErrorIsf(t, f.run(ctx, tx, false), sdkerrors.ErrInsufficientFee, "%s", name)
	}
	// Paying, every one of them is accepted (the exemption never refuses).
	for name, tx := range cases {
		if name == "zero gas" {
			continue
		}
		paying := tx
		paying.fee = sdk.NewCoins(sdk.NewInt64Coin(feeExemptTestDenom, int64(tx.gas)))
		require.NoErrorf(t, f.run(ctx, paying, false), "%s paying", name)
	}

	// Not listed in the parameters: no exemption, whatever the role table says.
	f.hub.listed = nil
	require.ErrorIs(t, f.run(ctx, zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false), sdkerrors.ErrInsufficientFee)
	f.hub.listed = []string{"/task.v1.MsgRecordDispatch"}
	require.ErrorIs(t, f.run(ctx, zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false), sdkerrors.ErrInsufficientFee)
	require.NoError(t, f.run(ctx, zeroFeeTx(f.builder, 300_000, recordMsg(t, f.builder)), false))
	// A listed type the role table does not know (the bridge bootstrap) is never exempt here.
	f.hub.listed = []string{"/cosmos.bank.v1beta1.MsgSend"}
	require.ErrorIs(t, f.run(ctx, zeroFeeTx(f.verifier, 100_000, sendMsg(t, f.verifier)), false), sdkerrors.ErrInsufficientFee)
}

// A partial fee is not an exemption: an exempt transaction carries no fee.
func TestV1FeeExemptionNeedsZeroFee(t *testing.T) {
	f := newFeeExemptFixture(t)
	ctx := f.ctx(10, "0.005")
	tx := zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier))
	tx.fee = sdk.NewCoins(sdk.NewInt64Coin(feeExemptTestDenom, 1))
	require.ErrorIs(t, f.run(ctx, tx, false), sdkerrors.ErrInsufficientFee)
	require.NoError(t, f.run(ctx, paidTx(f.verifier, 300_000, 0.005, commitMsg(t, f.verifier)), false))
	require.Zero(t, f.dec.perSigner[feeExemptTestSigner(t, f.verifier)], "a paying transaction takes no exempt slot")
}

func feeExemptTestSigner(t *testing.T, raw []byte) string {
	s, err := feeExemptTestCodec.BytesToString(raw)
	require.NoError(t, err)
	return s
}

func TestV1FeeExemptionPerSignerCapPerBlock(t *testing.T) {
	f := newFeeExemptFixture(t)
	ctx := f.ctx(10, "0.005")
	limit := int(hubtypes.RecommendedV1FeeBypassMaxTxsPerCortexSignerPerBlock)
	for i := 0; i < limit; i++ {
		require.NoErrorf(t, f.run(ctx, zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false), "exempt %d", i)
	}
	require.ErrorIs(t, f.run(ctx, zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false), sdkerrors.ErrInsufficientFee, "over the per-signer cap")
	// The same signer can still pay; another signer is unaffected.
	require.NoError(t, f.run(ctx, paidTx(f.verifier, 300_000, 0.005, commitMsg(t, f.verifier)), false))
	require.NoError(t, f.run(ctx, zeroFeeTx(f.worker, 300_000, materialMsg(t, f.worker)), false))
	// ReCheckTx after the next commit counts afresh.
	recheck := f.ctx(11, "0.005").WithIsReCheckTx(true)
	require.NoError(t, f.run(recheck, zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false))

	// A Builder has its own, larger cap.
	builderLimit := int(hubtypes.RecommendedV1FeeBypassMaxTxsPerBuilderSignerPerBlock)
	ctx = f.ctx(12, "0.005")
	for i := 0; i < builderLimit; i++ {
		require.NoErrorf(t, f.run(ctx, zeroFeeTx(f.builder, 1_000_000, recordMsg(t, f.builder)), false), "builder exempt %d", i)
	}
	require.ErrorIs(t, f.run(ctx, zeroFeeTx(f.builder, 1_000_000, recordMsg(t, f.builder)), false), sdkerrors.ErrInsufficientFee)
}

func TestV1FeeExemptionBlockGasBudget(t *testing.T) {
	f := newFeeExemptFixture(t)
	f.hub.maxGas = 1_000_000
	ctx := f.ctx(10, "0.005")
	require.NoError(t, f.run(ctx, zeroFeeTx(f.verifier, 600_000, commitMsg(t, f.verifier)), false))
	require.NoError(t, f.run(ctx, zeroFeeTx(f.worker, 400_000, materialMsg(t, f.worker)), false))
	require.ErrorIs(t, f.run(ctx, zeroFeeTx(f.worker, 1, materialMsg(t, f.worker)), false), sdkerrors.ErrInsufficientFee, "budget spent")
	require.NoError(t, f.run(f.ctx(11, "0.005"), zeroFeeTx(f.worker, 1_000_000, materialMsg(t, f.worker)), false), "next block")
	require.ErrorIs(t, f.run(f.ctx(12, "0.005"), zeroFeeTx(f.builder, 1_000_001, recordMsg(t, f.builder)), false), sdkerrors.ErrInsufficientFee)
}

// A transaction refused after the exemption decorator gives its slot back.
func TestV1FeeExemptionReleasesARefusedTransaction(t *testing.T) {
	f := newFeeExemptFixture(t)
	ctx := f.ctx(10, "0.005")
	fail := func(sdk.Context, sdk.Tx, bool) (sdk.Context, error) {
		return ctx, errors.New("signature verification failed")
	}
	signer := feeExemptTestSigner(t, f.verifier)
	for i := 0; i < 40; i++ {
		_, err := f.dec.AnteHandle(ctx, zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false, fail)
		require.Error(t, err)
	}
	require.Zero(t, f.dec.perSigner[signer])
	require.Zero(t, f.dec.gas)
	require.NoError(t, f.run(ctx, zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false))
}

// Simulate, FinalizeBlock and ProcessProposal never read a minimum gas price:
// a zero-fee transaction passes there whoever sends it, and with any local
// price, so a validator with another price accepts the same block. The
// exemption takes no slot outside CheckTx.
func TestV1FeeExemptionLeavesBlockExecutionAlone(t *testing.T) {
	f := newFeeExemptFixture(t)
	for _, price := range []string{"", "0.005", "1"} {
		deliver := f.ctx(10, price).WithIsCheckTx(false)
		for _, tx := range []feeExemptTestTx{
			zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)),
			zeroFeeTx(f.stranger, 300_000, commitMsg(t, f.stranger)),
			zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier), sendMsg(t, f.verifier)),
		} {
			require.NoError(t, f.run(deliver, tx, false), "price %q", price)
			require.NoError(t, f.run(f.ctx(10, price), tx, true), "simulate, price %q", price)
		}
	}
	require.Empty(t, f.dec.perSigner)
	// At price 0 nothing is counted either and nothing changes.
	zero := f.ctx(10, "")
	for i := 0; i < 40; i++ {
		require.NoError(t, f.run(zero, zeroFeeTx(f.stranger, 300_000, commitMsg(t, f.stranger)), false))
		require.NoError(t, f.run(zero, zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false))
	}
	require.Empty(t, f.dec.perSigner)
}

// The decorator consumes the same gas in every mode and whatever the fee, so a
// simulation sizes the transaction it signs; with the Default (empty) list, and
// for any transaction with an unlisted message, it consumes none.
func TestV1FeeExemptionGasIsModeIndependent(t *testing.T) {
	f := newFeeExemptFixture(t)
	gasOf := func(ctx sdk.Context, tx sdk.Tx, simulate bool) uint64 {
		before := ctx.GasMeter().GasConsumed()
		_, _ = f.dec.AnteHandle(ctx, tx, simulate, func(c sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) { return c, nil })
		return ctx.GasMeter().GasConsumed() - before
	}
	for _, tc := range []struct {
		name string
		tx   func(fee bool) feeExemptTestTx
	}{
		{"verifier", func(fee bool) feeExemptTestTx {
			if fee {
				return paidTx(f.verifier, 300_000, 0.005, commitMsg(t, f.verifier))
			}
			return zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier))
		}},
		{"builder", func(fee bool) feeExemptTestTx {
			if fee {
				return paidTx(f.builder, 300_000, 0.005, recordMsg(t, f.builder))
			}
			return zeroFeeTx(f.builder, 300_000, recordMsg(t, f.builder))
		}},
		{"stranger", func(fee bool) feeExemptTestTx {
			if fee {
				return paidTx(f.stranger, 300_000, 0.005, recordMsg(t, f.stranger))
			}
			return zeroFeeTx(f.stranger, 300_000, recordMsg(t, f.stranger))
		}},
	} {
		want := gasOf(f.ctx(20, "0.005"), tc.tx(false), false)
		require.NotZero(t, want, tc.name)
		require.Equal(t, want, gasOf(f.ctx(21, "0.005"), tc.tx(true), false), "%s paying", tc.name)
		require.Equal(t, want, gasOf(f.ctx(22, "0.005"), tc.tx(false), true), "%s simulate", tc.name)
		require.Equal(t, want, gasOf(f.ctx(23, "0.005").WithIsCheckTx(false), tc.tx(false), false), "%s deliver", tc.name)
		require.Equal(t, want, gasOf(f.ctx(24, "").WithIsCheckTx(false), tc.tx(false), false), "%s deliver at price 0", tc.name)
	}
	require.Zero(t, gasOf(f.ctx(30, "0.005"), zeroFeeTx(f.verifier, 100_000, sendMsg(t, f.verifier)), false))
	require.Zero(t, gasOf(f.ctx(30, "0.005"), zeroFeeTx(f.verifier, 100_000, commitMsg(t, f.verifier), sendMsg(t, f.verifier)), false))
	f.hub.listed = nil
	require.Zero(t, gasOf(f.ctx(31, "0.005"), zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false))
}

func TestV1FeeExemptionConcurrentCheckTx(t *testing.T) {
	f := newFeeExemptFixture(t)
	limit := int(hubtypes.RecommendedV1FeeBypassMaxTxsPerCortexSignerPerBlock)
	results := make(chan error, 4*limit)
	for i := 0; i < 4*limit; i++ {
		go func() {
			results <- f.run(f.ctx(10, "0.005"), zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false)
		}()
	}
	accepted := 0
	for i := 0; i < 4*limit; i++ {
		if err := <-results; err == nil {
			accepted++
		} else {
			require.ErrorIs(t, err, sdkerrors.ErrInsufficientFee)
		}
	}
	require.Equal(t, limit, accepted, fmt.Sprintf("exactly the cap of %d is admitted", limit))
}

// Members of a custody account pay nothing for its messages, within their own caps,
// and for nothing else.
func TestFeeExemptionOfCustodySigners(t *testing.T) {
	f := newFeeExemptFixture(t)
	memberRaw, member := feeExemptTestAddr(t, 0x66)
	signers := feeExemptTestCustody{member: true}
	f.dec.custody = signers
	approve := &custodytypes.MsgCustodyApprove{MemberAddress: member}
	ctx := f.ctx(10, "0.005")
	require.ErrorIs(t, f.run(ctx, zeroFeeTx(memberRaw, 300_000, approve), false), sdkerrors.ErrInsufficientFee, "not listed")
	f.hub.listed = hubtypes.DefaultHubParams().WithV1FeeBypassRecommended().WithCustodyFeeBypass().Phase0.FeeBypassTypeUrls

	for name, tx := range map[string]feeExemptTestTx{
		"not a member":         zeroFeeTx(f.verifier, 300_000, approve),
		"two at once":          zeroFeeTx(memberRaw, 300_000, approve, approve),
		"with a transfer":      zeroFeeTx(memberRaw, 300_000, approve, sendMsg(t, memberRaw)),
		"with a task message":  zeroFeeTx(memberRaw, 300_000, approve, commitMsg(t, memberRaw)),
		"after a task message": zeroFeeTx(memberRaw, 300_000, commitMsg(t, memberRaw), approve),
		"a task message alone": zeroFeeTx(memberRaw, 300_000, commitMsg(t, memberRaw)),
		"without gas":          zeroFeeTx(memberRaw, 0, approve),
		"over the gas of a tx": zeroFeeTx(memberRaw, hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx+1, approve),
	} {
		require.ErrorIs(t, f.run(ctx, tx, false), sdkerrors.ErrInsufficientFee, name)
	}
	require.NoError(t, f.run(ctx, zeroFeeTx(memberRaw, hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx, approve), false))
	require.ErrorIs(t, f.run(ctx, zeroFeeTx(memberRaw, 300_000, approve), false), sdkerrors.ErrInsufficientFee, "over the cap of a block")
	require.NoError(t, f.run(f.ctx(11, "0.005"), zeroFeeTx(memberRaw, 300_000, approve), false))

	// The total of all signers is their own: it leaves that of the duties alone, and
	// used up duties leave it alone.
	full := f.ctx(12, "0.005")
	require.NoError(t, f.run(full, zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false))
	f.dec.gas = f.hub.maxGas
	admitted := uint64(0)
	for i := range byte(10) {
		raw, address := feeExemptTestAddr(t, 0x70+i)
		signers[address] = true
		tx := zeroFeeTx(raw, hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx, &custodytypes.MsgCustodyApprove{MemberAddress: address})
		if f.run(full, tx, false) == nil {
			admitted += hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx
		}
	}
	require.Equal(t, hubtypes.RecommendedV1MaxCustodyBypassGasPerBlock, admitted)
	require.Equal(t, f.hub.maxGas, f.dec.gas)
	require.NoError(t, f.run(f.ctx(13, "0.005"), zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false))
}

// Whatever the other custody messages use, and those that are urgent for another
// account, a threshold of members can act for their account in every block.
func TestUrgentCustodyMessagesKeepTheirOwnQuota(t *testing.T) {
	f := newFeeExemptFixture(t)
	f.hub.listed = hubtypes.DefaultHubParams().WithV1FeeBypassRecommended().WithCustodyFeeBypass().Phase0.FeeBypassTypeUrls
	signers := feeExemptTestCustody{}
	f.dec.custody = signers
	const most = hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx
	raws, addresses := make([][]byte, 8), make([]string, 8)
	for i := range raws {
		raws[i], addresses[i] = feeExemptTestAddr(t, 0x70+byte(i))
		signers[addresses[i]] = true
	}
	ordinary := func(i int) feeExemptTestTx {
		return zeroFeeTx(raws[i], most, &custodytypes.MsgCustodyApprove{MemberAddress: addresses[i]})
	}
	review := func(i int, custodyID uint64) feeExemptTestTx {
		return zeroFeeTx(raws[i], most, &custodytypes.MsgCustodyReviewPenalties{MemberAddress: addresses[i], CustodyId: custodyID})
	}
	for height := range int64(2) {
		ctx := f.ctx(10+height, "0.005")
		for i := range 3 {
			require.NoError(t, f.run(ctx, ordinary(i), false))
		}
		require.ErrorIs(t, f.run(ctx, ordinary(3), false), sdkerrors.ErrInsufficientFee, "the shared total is used up")
		for i := range 3 {
			require.NoError(t, f.run(ctx, review(5+i, 4), false), "for another account")
		}
		require.ErrorIs(t, f.run(ctx, review(4, 4), false), sdkerrors.ErrInsufficientFee, "the total of account 4 is used up")
		require.NoError(t, f.run(ctx, review(0, 3), false), "a message that could wait does not count")
		require.ErrorIs(t, f.run(ctx, review(0, 3), false), sdkerrors.ErrInsufficientFee, "one per signer")
		require.ErrorIs(t, f.run(ctx, review(0, 5), false), sdkerrors.ErrInsufficientFee, "one per signer for all accounts")
		require.NoError(t, f.run(ctx, review(1, 3), false))
		require.NoError(t, f.run(ctx, review(2, 3), false))
		require.Zero(t, f.dec.gas)
	}
	require.Equal(t, uint64(30_000_000), hubtypes.RecommendedV1MaxCustodyBypassGasPerBlock)

	// Nor do the duties of a member who also runs a node take up the urgent message.
	node := feeExemptTestSigner(t, f.verifier)
	signers[node] = true
	ctx := f.ctx(12, "0.005")
	require.NoError(t, f.run(ctx, zeroFeeTx(f.verifier, 300_000, commitMsg(t, f.verifier)), false))
	urgent := zeroFeeTx(f.verifier, most, &custodytypes.MsgCustodyReviewPenalties{MemberAddress: node, CustodyId: 3})
	require.NoError(t, f.run(ctx, urgent, false))
}
