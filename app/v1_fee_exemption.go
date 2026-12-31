package app

import (
	"context"
	"slices"
	"sort"
	"sync"

	"cosmossdk.io/core/address"
	sdkmath "cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// V1 protocol fee exemption (product decision 2026-12-15).
//
// On a chain that charges fees, the V1 protocol messages of the system's own
// Workers, Verifiers and Task Builders carry no fee; every other transaction
// still pays gas × the node's minimum gas price.
//
// The minimum gas price is a per-node mempool rule: the SDK fee checker applies
// it in CheckTx (and ReCheckTx) only, and a zero fee deducts nothing. So the
// whole exemption is to clear that floor for an exempt CheckTx, exactly as the
// bridge bootstrap exemption does. Block execution (FinalizeBlock, Prepare and
// ProcessProposal, simulate) never consults a minimum gas price, so a node with
// another local price accepts the same blocks and nothing here can make a block
// invalid.
//
// A transaction is exempt only when all of these hold:
//   - it carries no fee coin and no fee granter, has one signer, and 1..8 messages,
//     or one if it is a message of a custody account;
//   - every message type is in Phase0ParamsV1.fee_bypass_type_urls AND in
//     v1FeeExemptRoles below, and the signer holds one of the roles that
//     message names: a Worker or Verifier is the current, active Cortex service
//     address of an operator with a live service bond (REGISTERED or ACTIVE,
//     active bond > 0) whose role lock is VERIFIER for a Verifier and not
//     VERIFIER for a Worker; a Task Builder is the current service address of a
//     Builder in the BuilderSet in force (the authority the chain admits V1
//     Builder messages under);
//     a custody signer is a current member or the hot operator of a custody
//     account;
//   - its gas_wanted is at most the per-transaction cap of the signer's role;
//   - in this node's mempool, the signer has fewer exempt transactions admitted
//     for this block than its role's per-block cap and the exempt gas admitted
//     for this block stays within Phase0ParamsV1.max_bypass_gas_per_block. The
//     signers of custody accounts are counted apart, against a total of their own,
//     and what is urgent for one of these accounts against a total of that account;
//   - a compensation claim, or a request to stop or resume the orders of a Worker, is alone
//     in the transaction and would change something in the next block (freeOnlyWhenDue), and
//     so is the renewal or withdrawal of a node's model support (upkeepDecorator).
//
// A near miss is never an error: the transaction is simply not exempt and the
// ordinary fee rule applies (a zero-fee transaction is then refused in CheckTx
// with insufficient fee, and the sender pays). The role lookups run, metered, for
// every transaction whose messages are all listed, whatever its fee, gas or
// execution mode, so simulate, CheckTx and FinalizeBlock consume the same gas.
// With the Default (empty) list nothing is read and no gas changes.

type v1FeeRole uint8

const (
	v1FeeRoleWorker v1FeeRole = 1 << iota
	v1FeeRoleVerifier
	v1FeeRoleBuilder
	v1FeeRoleReferenceVerifier
	v1FeeRoleCustody
)

// v1FeeExemptRoles names, for each V1 protocol message the exemption may
// cover, the roles that may send it free. A type listed in
// fee_bypass_type_urls but absent here (the bridge bootstrap message, say) is
// never exempt through this path.
var v1FeeExemptRoles = map[string]v1FeeRole{
	// Worker
	"/hub.v1.MsgRequestAdmissionCheck":        v1FeeRoleWorker,
	"/hub.v1.MsgBatchConfirmModelSupport":     v1FeeRoleWorker | v1FeeRoleVerifier,
	"/hub.v1.MsgWithdrawModelSupport":         v1FeeRoleWorker | v1FeeRoleVerifier,
	"/task.v1.MsgClaimDispatchCompensation":   v1FeeRoleWorker,
	"/task.v1.MsgSubmitSignedMaterialReceipt": v1FeeRoleWorker,
	"/task.v1.MsgRegisterAuditMaterial":       v1FeeRoleWorker,
	"/task.v1.MsgSetWorkerServicePause":       v1FeeRoleWorker,
	"/task.v1.MsgSubmitInferReceipt":          v1FeeRoleWorker | v1FeeRoleBuilder,
	// Verifier
	"/task.v1.MsgSubmitVerifyCommit":     v1FeeRoleVerifier,
	"/task.v1.MsgSubmitVerifyResult":     v1FeeRoleVerifier,
	"/task.v1.MsgSubmitReferenceVerdict": v1FeeRoleVerifier | v1FeeRoleReferenceVerifier,
	"/task.v1.MsgReportDataUnavailable":  v1FeeRoleVerifier,
	// Task Builder
	"/task.v1.MsgRecordDispatch":              v1FeeRoleBuilder,
	"/task.v1.MsgBatchSubmitInferReceipts":    v1FeeRoleBuilder,
	"/task.v1.MsgAttestSlowReceipts":          v1FeeRoleBuilder,
	"/task.v1.MsgBatchAttestMaterialReceipts": v1FeeRoleBuilder,
	"/task.v1.MsgBuilderHeartbeat":            v1FeeRoleBuilder,
	"/task.v1.MsgSetInfraOutage":              v1FeeRoleBuilder,
	"/task.v1.MsgResolveMaterialDispute":      v1FeeRoleBuilder,
	"/task.v1.MsgBatchSubmitVerifyCommit":     v1FeeRoleBuilder,
	"/task.v1.MsgBatchSubmitVerifyResult":     v1FeeRoleBuilder,
	"/task.v1.MsgCommitProbeBatchRoot":        v1FeeRoleBuilder,
	"/task.v1.MsgRevealProbeTask":             v1FeeRoleBuilder,
	"/task.v1.MsgDeclareProbeBatch":           v1FeeRoleBuilder,
	"/task.v1.MsgReportProbeRefusal":          v1FeeRoleBuilder,
	"/task.v1.MsgRespondDispatchChallenge":    v1FeeRoleBuilder,
	"/task.v1.MsgRebutDispatchCompensation":   v1FeeRoleBuilder,
	// Members and hot operators of custody accounts
	"/custody.v1.MsgCustodyAcceptCanceller":         v1FeeRoleCustody,
	"/custody.v1.MsgCustodyApprove":                 v1FeeRoleCustody,
	"/custody.v1.MsgCustodyCancel":                  v1FeeRoleCustody,
	"/custody.v1.MsgCustodyCancelTimelocked":        v1FeeRoleCustody,
	"/custody.v1.MsgCustodyDismissFreezeCause":      v1FeeRoleCustody,
	"/custody.v1.MsgCustodyHotWithdraw":             v1FeeRoleCustody,
	"/custody.v1.MsgCustodyMint":                    v1FeeRoleCustody,
	"/custody.v1.MsgCustodyPauseIssuance":           v1FeeRoleCustody,
	"/custody.v1.MsgCustodyProposeEmergency":        v1FeeRoleCustody,
	"/custody.v1.MsgCustodyRemint":                  v1FeeRoleCustody,
	"/custody.v1.MsgCustodyResolveConvictionReview": v1FeeRoleCustody,
	"/custody.v1.MsgCustodyResolveSettlementReview": v1FeeRoleCustody,
	"/custody.v1.MsgCustodyResumeIssuance":          v1FeeRoleCustody,
	"/custody.v1.MsgCustodyReviewPenalties":         v1FeeRoleCustody,
	"/custody.v1.MsgCustodySetIssuanceParams":       v1FeeRoleCustody,
	"/custody.v1.MsgCustodySetLimits":               v1FeeRoleCustody,
	"/custody.v1.MsgCustodySetMembers":              v1FeeRoleCustody,
	"/custody.v1.MsgCustodyTransfer":                v1FeeRoleCustody,
	"/custody.v1.MsgCustodyVetoEmergency":           v1FeeRoleCustody,
	"/custody.v1.MsgCustodyWithdrawEmergency":       v1FeeRoleCustody,
}

// v1FeeExemptionState is what the decorator reads from the chain.
type v1FeeExemptionState interface {
	V1FeeBypassParams(ctx context.Context) ([]string, uint64, error)
	V1FeeExemptCortexRole(ctx context.Context, serviceAddress string) (hubtypes.ServiceRoleLockV1, bool)
	nodeUpkeepState
}

// v1BuilderServiceState answers whether an address is a current Task Builder
// service (x/task's dispatchSubmitterAuthority), and whether a compensation claim is due.
type v1BuilderServiceState interface {
	IsActiveTaskBuilderService(ctx context.Context, submitter string) bool
	dispatchClaimState
}

// v1ReferenceVerifierState answers whether an address is an active V1 reference
// Verifier operator or its current active Cortex service address.
type v1ReferenceVerifierState interface {
	IsActiveV1ReferenceSigner(ctx context.Context, signer string) bool
}

// custodySignerState answers whether an address signs for a custody account.
type custodySignerState interface {
	IsCustodySigner(ctx context.Context, address string) (bool, error)
	// UrgentFor names the custody account that msg is urgent for, and its threshold.
	UrgentFor(ctx context.Context, msg sdk.Msg) (custodyID uint64, threshold uint32, urgent bool)
}

// v1FeeExemptionLimits are the mempool admission bounds of exempt transactions.
type v1FeeExemptionLimits struct {
	maxTxsPerCortexSigner  uint32
	maxTxsPerBuilderSigner uint32
	maxTxsPerCustodySigner uint32
	maxGasPerCortexTx      uint64
	maxGasPerBuilderTx     uint64
	maxGasPerCustodyTx     uint64
	maxCustodyGasPerBlock  uint64
	maxMsgsPerTx           int
}

func recommendedV1FeeExemptionLimits() v1FeeExemptionLimits {
	return v1FeeExemptionLimits{
		maxTxsPerCortexSigner:  hubtypes.RecommendedV1FeeBypassMaxTxsPerCortexSignerPerBlock,
		maxTxsPerBuilderSigner: hubtypes.RecommendedV1FeeBypassMaxTxsPerBuilderSignerPerBlock,
		maxTxsPerCustodySigner: hubtypes.RecommendedV1FeeBypassMaxTxsPerCustodySignerPerBlock,
		maxGasPerCustodyTx:     hubtypes.RecommendedV1FeeBypassMaxGasPerCustodyTx,
		maxCustodyGasPerBlock:  hubtypes.RecommendedV1MaxCustodyBypassGasPerBlock,
		maxGasPerCortexTx:      hubtypes.RecommendedV1FeeBypassMaxGasPerCortexTx,
		maxGasPerBuilderTx:     hubtypes.RecommendedV1FeeBypassMaxGasPerBuilderTx,
		maxMsgsPerTx:           hubtypes.V1FeeBypassMaxMsgsPerTx,
	}
}

// v1FeeExemptionDecorator runs after the gas meter is set up and ValidateBasic
// has passed, immediately before the SDK fee decorator.
type v1FeeExemptionDecorator struct {
	hub     v1FeeExemptionState
	builder v1BuilderServiceState
	custody custodySignerState
	codec   address.Codec
	limits  v1FeeExemptionLimits

	// Mempool admission counters of the block being built: per signer, and the
	// exempt gas_wanted of all signers, once for custody accounts and once for all
	// other messages. They are reset when the CheckTx height
	// changes (after every commit, before the mempool is rechecked).
	mu        sync.Mutex
	height    int64
	perSigner map[string]uint32
	gas       uint64

	// custodyUse has the counters of custody messages by the account they are urgent
	// for, and at 0 those of all that can wait.
	custodyUse map[uint64]*v1FeeCustodyUse
	// urgentPerSigner counts the urgent messages of a signer for all accounts, so
	// that a few keys of many accounts cannot fill a block.
	urgentPerSigner map[string]uint32
}

type v1FeeCustodyUse struct {
	perSigner map[string]uint32
	gas       uint64
}

func newV1FeeExemptionDecorator(hub v1FeeExemptionState, builder v1BuilderServiceState, custody custodySignerState, codec address.Codec, limits v1FeeExemptionLimits) *v1FeeExemptionDecorator {
	return &v1FeeExemptionDecorator{hub: hub, builder: builder, custody: custody, codec: codec, limits: limits, perSigner: map[string]uint32{}, custodyUse: map[uint64]*v1FeeCustodyUse{}, urgentPerSigner: map[string]uint32{}}
}

// v1FeeExemptCandidate is a transaction whose messages are all exemptable and
// whose signer holds the roles they need.
type v1FeeExemptCandidate struct {
	signer         string
	builder        bool
	custody        bool
	upkeep         bool
	urgentFor      uint64
	gasWanted      uint64
	zeroFee        bool
	maxGasPerBlock uint64
}

// evaluate decides, from the transaction and the chain state alone, whether tx
// could be exempt. It never fails: anything unexpected makes it not exempt.
func (d *v1FeeExemptionDecorator) evaluate(ctx sdk.Context, tx sdk.Tx) (v1FeeExemptCandidate, bool) {
	var none v1FeeExemptCandidate
	msgs := tx.GetMsgs()
	if len(msgs) == 0 || len(msgs) > d.limits.maxMsgsPerTx {
		return none, false
	}
	needs := make([]v1FeeRole, len(msgs))
	for i, msg := range msgs {
		roles, known := v1FeeExemptRoles[sdk.MsgTypeURL(msg)]
		if !known {
			return none, false
		}
		needs[i] = roles
	}
	// Only now is anything read. The parameter read is not metered: it is one
	// bounded read, and leaving it out of the gas keeps every transaction's gas
	// unchanged while the list is empty.
	listed, maxGasPerBlock, err := d.hub.V1FeeBypassParams(ctx.WithGasMeter(storetypes.NewInfiniteGasMeter()))
	if err != nil || len(listed) == 0 {
		return none, false
	}
	for _, msg := range msgs {
		url := sdk.MsgTypeURL(msg)
		if i := sort.SearchStrings(listed, url); i >= len(listed) || listed[i] != url {
			return none, false
		}
	}
	feeTx, ok := tx.(sdk.FeeTx)
	if !ok || len(feeTx.FeeGranter()) != 0 {
		return none, false
	}
	sigTx, ok := tx.(authsigning.SigVerifiableTx)
	if !ok {
		return none, false
	}
	signers, err := sigTx.GetSigners()
	if err != nil || len(signers) != 1 {
		return none, false
	}
	signer, err := d.codec.BytesToString(signers[0])
	if err != nil {
		return none, false
	}
	// The role lookups below are metered on ctx, for every listed transaction.
	if needs[0] == v1FeeRoleCustody {
		return d.evaluateCustody(ctx, needs, feeTx, signer)
	}
	cortexRole, isCortex := d.hub.V1FeeExemptCortexRole(ctx, signer)
	isBuilder := false
	builderChecked := false
	isReferenceVerifier := false
	referenceVerifierChecked := false
	for _, roles := range needs {
		allowed := false
		if isCortex {
			if roles&v1FeeRoleVerifier != 0 && cortexRole == hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER {
				allowed = true
			}
			if roles&v1FeeRoleWorker != 0 && cortexRole != hubtypes.ServiceRoleLockV1_SERVICE_ROLE_LOCK_V1_VERIFIER {
				allowed = true
			}
		}
		if !allowed && roles&v1FeeRoleReferenceVerifier != 0 {
			if !referenceVerifierChecked {
				if refState, ok := d.builder.(v1ReferenceVerifierState); ok {
					isReferenceVerifier = refState.IsActiveV1ReferenceSigner(ctx, signer)
				}
				referenceVerifierChecked = true
			}
			allowed = isReferenceVerifier
		}
		if !allowed && roles&v1FeeRoleBuilder != 0 {
			if !builderChecked {
				isBuilder, builderChecked = d.builder.IsActiveTaskBuilderService(ctx, signer), true
			}
			allowed = isBuilder
		}
		if !allowed {
			return none, false
		}
	}
	candidate := v1FeeExemptCandidate{
		signer: signer, builder: isBuilder, gasWanted: feeTx.GetGas(),
		zeroFee: feeTx.GetFee().IsZero(), maxGasPerBlock: maxGasPerBlock,
	}
	maxGas := d.limits.maxGasPerCortexTx
	if candidate.builder {
		maxGas = d.limits.maxGasPerBuilderTx
	}
	if candidate.gasWanted == 0 || candidate.gasWanted > maxGas {
		return none, false
	}
	if !freeOnlyWhenDue(policyContext(ctx), d.builder, tx) {
		return none, false
	}
	if candidate.upkeep = slices.ContainsFunc(msgs, isUpkeepMsg); candidate.upkeep && (len(msgs) != 1 || candidate.gasWanted < minFreeClaimGas) {
		return none, false
	}
	return candidate, true
}

// evaluateCustody is the rest of evaluate for a message of a custody account, which
// shares a transaction with no other.
func (d *v1FeeExemptionDecorator) evaluateCustody(ctx sdk.Context, needs []v1FeeRole, feeTx sdk.FeeTx, signer string) (v1FeeExemptCandidate, bool) {
	if len(needs) != 1 {
		return v1FeeExemptCandidate{}, false
	}
	signs, err := d.custody.IsCustodySigner(ctx, signer)
	gas := feeTx.GetGas()
	if err != nil || !signs || gas == 0 || gas > d.limits.maxGasPerCustodyTx {
		return v1FeeExemptCandidate{}, false
	}
	return v1FeeExemptCandidate{
		signer: signer, custody: true, gasWanted: gas, zeroFee: feeTx.GetFee().IsZero(), maxGasPerBlock: d.limits.maxCustodyGasPerBlock,
	}, true
}

// urgent gives an urgent message the total of its custody account. As many members as
// the threshold can each use up the gas of a transaction there, and fewer than the
// threshold can never keep the others out. The lookup is not metered, because only
// CheckTx makes it.
func (d *v1FeeExemptionDecorator) urgent(ctx sdk.Context, c v1FeeExemptCandidate, msg sdk.Msg) v1FeeExemptCandidate {
	id, threshold, urgent := d.custody.UrgentFor(ctx.WithGasMeter(storetypes.NewInfiniteGasMeter()), msg)
	if urgent {
		c.urgentFor, c.maxGasPerBlock = id, uint64(threshold)*d.limits.maxGasPerCustodyTx
	}
	return c
}

// counters returns the counters c is booked in.
func (d *v1FeeExemptionDecorator) counters(c v1FeeExemptCandidate) (map[string]uint32, *uint64) {
	if c.custody {
		use := d.custodyUse[c.urgentFor]
		if use == nil {
			use = &v1FeeCustodyUse{perSigner: map[string]uint32{}}
			if c.urgentFor != 0 {
				use.perSigner = d.urgentPerSigner
			}
			d.custodyUse[c.urgentFor] = use
		}
		return use.perSigner, &use.gas
	}
	return d.perSigner, &d.gas
}

// reserve books one exempt admission of c for the CheckTx height of ctx.
func (d *v1FeeExemptionDecorator) reserve(ctx sdk.Context, c v1FeeExemptCandidate) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if height := ctx.BlockHeight(); height != d.height {
		d.height, d.perSigner, d.gas = height, map[string]uint32{}, 0
		d.custodyUse, d.urgentPerSigner = map[uint64]*v1FeeCustodyUse{}, map[string]uint32{}
	}
	limit := d.limits.maxTxsPerCortexSigner
	if c.builder {
		limit = d.limits.maxTxsPerBuilderSigner
	}
	if c.custody {
		limit = d.limits.maxTxsPerCustodySigner
	}
	perSigner, gas := d.counters(c)
	if perSigner[c.signer] >= limit || c.gasWanted > c.maxGasPerBlock || *gas > c.maxGasPerBlock-c.gasWanted {
		return false
	}
	perSigner[c.signer]++
	*gas += c.gasWanted
	return true
}

// release returns a reservation whose transaction was then refused.
func (d *v1FeeExemptionDecorator) release(ctx sdk.Context, c v1FeeExemptCandidate) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ctx.BlockHeight() != d.height {
		return
	}
	perSigner, gas := d.counters(c)
	if perSigner[c.signer] > 0 {
		perSigner[c.signer]--
	}
	if *gas >= c.gasWanted {
		*gas -= c.gasWanted
	}
}

// feeRequiredAt is the SDK's refusal of a transaction without a fee.
func feeRequiredAt(prices sdk.DecCoins, gas uint64) error {
	required := make(sdk.Coins, len(prices))
	for i, price := range prices {
		required[i] = sdk.NewCoin(price.Denom, price.Amount.MulInt(sdkmath.NewIntFromUint64(gas)).Ceil().RoundInt())
	}
	return sdkerrors.ErrInsufficientFee.Wrapf("insufficient fees; got: %s required: %s", sdk.Coins{}, required)
}

func (d *v1FeeExemptionDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	candidate, eligible := d.evaluate(ctx, tx)
	// Only an exempt CheckTx/ReCheckTx changes anything: no other mode reads the
	// minimum gas price, and a paying transaction needs no exemption.
	if !eligible || !candidate.zeroFee || simulate || !ctx.IsCheckTx() || ctx.MinGasPrices().IsZero() {
		return next(ctx, tx, simulate)
	}
	if candidate.custody {
		candidate = d.urgent(ctx, candidate, tx.GetMsgs()[0])
	}
	if !d.reserve(ctx, candidate) {
		ctx.Logger().Debug("V1 fee exemption: per-block cap reached; the ordinary fee applies",
			"signer", candidate.signer, "gas_wanted", candidate.gasWanted)
		return next(ctx, tx, simulate)
	}
	exempt := ctx.WithMinGasPrices(sdk.DecCoins{})
	if candidate.upkeep {
		// upkeepDecorator decides the rest after the signatures.
		exempt = withUpkeepCheck(exempt, upkeepCheck{node: d.hub, windows: d.builder, holder: candidate.signer, refusal: feeRequiredAt(ctx.MinGasPrices(), candidate.gasWanted)})
	}
	newCtx, err := next(exempt, tx, simulate)
	if err != nil {
		d.release(ctx, candidate)
		return newCtx, err
	}
	return newCtx.WithMinGasPrices(ctx.MinGasPrices()), nil
}
