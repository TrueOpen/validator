package types

import (
	"fmt"
	"math"
	"math/big"
	"math/bits"
	"slices"

	sdkmath "cosmossdk.io/math"
)

// The transaction policy: what every block, and not only each node's mempool,
// requires of a transaction's fee, and which protocol messages need none.

const (
	// TxPolicyRuleVersionV1 is the only rule set there is; version 0 is off.
	TxPolicyRuleVersionV1 = uint32(1)

	// MaxTxPolicyGasPrice is the highest price per gas a policy may set, in the
	// smallest unit of the business denom.
	MaxTxPolicyGasPrice = uint64(1_000)
	// MaxTxPolicyPriceStep is how many times the price may rise or fall in one
	// update. Turning the policy on or off is not a step.
	MaxTxPolicyPriceStep = uint64(10)
	// MaxTxPolicyExemptMsgs bounds the messages of a transaction without a fee.
	MaxTxPolicyExemptMsgs = 8

	maxTxPolicyGas    = uint64(1_000_000_000_000)
	maxTxPolicyBlocks = uint64(10_000_000)
	// A lower limit would refuse messages the chain itself waits for: a commit
	// was measured at 298,000 gas, a slow receipt at 452,000.
	minTxPolicyDutyGas = uint64(600_000)
	// A full dispatch record needs about 17,000,000.
	minTxPolicyGatewayGas    = uint64(20_000_000)
	minTxPolicyOrdinaryGas   = uint64(1_000_000)
	minTxPolicyOrdinaryBytes = uint64(16 * 1024)
)

// NodeDutyMsgTypeURLs are the messages the chain waits for from a GPU node or a
// verifier. Not sending one costs a penalty or the pay for work already done.
var NodeDutyMsgTypeURLs = []string{
	"/task.v1.MsgRegisterAuditMaterial",
	"/task.v1.MsgReportDataUnavailable",
	"/task.v1.MsgSubmitInferReceipt",
	"/task.v1.MsgSubmitReferenceVerdict",
	"/task.v1.MsgSubmitSignedMaterialReceipt",
	"/task.v1.MsgSubmitVerifyCommit",
	"/task.v1.MsgSubmitVerifyResult",
}

// GatewayDutyMsgTypeURLs are the answers a gateway owes: without one the
// challenge or claim against it stands.
var GatewayDutyMsgTypeURLs = []string{
	"/task.v1.MsgRebutDispatchCompensation",
	"/task.v1.MsgRespondDispatchChallenge",
}

// ValidatorDutyMsgTypeURLs are what the chain waits for from a validator: its consent
// to an emergency upgrade.
var ValidatorDutyMsgTypeURLs = []string{"/timelock.v1.MsgSignEmergencyUpgrade"}

// GatewayQuotaMsgTypeURLs are the messages a gateway sends from its allowance.
var GatewayQuotaMsgTypeURLs = []string{
	"/hub.v1.MsgBatchConfirmModelSupport",
	"/task.v1.MsgAttestSlowReceipts",
	"/task.v1.MsgBatchAttestMaterialReceipts",
	"/task.v1.MsgBatchSubmitInferReceipts",
	"/task.v1.MsgBatchSubmitVerifyCommit",
	"/task.v1.MsgBatchSubmitVerifyResult",
	"/task.v1.MsgBuilderHeartbeat",
	"/task.v1.MsgCommitProbeBatchRoot",
	"/task.v1.MsgDeclareProbeBatch",
	"/task.v1.MsgRecordDispatch",
	"/task.v1.MsgReportProbeRefusal",
	"/task.v1.MsgResolveMaterialDispute",
	"/task.v1.MsgRevealProbeTask",
	"/task.v1.MsgSetInfraOutage",
	"/task.v1.MsgSubmitInferReceipt",
}

// ChallengeQuotaMsgTypeURLs are what a GPU node sends from its allowance: the
// dispatch challenges, its compensation claims, its request for an admission check, that to
// stop or resume its orders, the withdrawal of its model support and its return after a
// suspension. The last two, and MsgBatchConfirmModelSupport of a node that renews its own
// support, have an allowance of the same size apart from the others.
var ChallengeQuotaMsgTypeURLs = []string{
	"/hub.v1.MsgReactivateVerifier",
	"/hub.v1.MsgRequestAdmissionCheck",
	"/hub.v1.MsgWithdrawModelSupport",
	"/task.v1.MsgChallengeDispatchDoubleDispatch",
	"/task.v1.MsgChallengeDispatchDraw",
	"/task.v1.MsgChallengeDispatchOmission",
	"/task.v1.MsgChallengeDispatchSkip",
	"/task.v1.MsgClaimDispatchCompensation",
	"/task.v1.MsgReportDispatchRosterUnavailable",
	"/task.v1.MsgSetWorkerServicePause",
}

// RecommendedTxPolicyParams is the policy a mainnet starts with, at 0.005 uusdc per gas.
func RecommendedTxPolicyParams() TxPolicyParamsV1 {
	// At least twice the most gas measured for each message on a private chain and
	// in keeper tests.
	const reportGas, commitGas, revealGas, receiptGas = 600_000, 800_000, 1_000_000, 1_000_000
	return TxPolicyParamsV1{
		RuleVersion:            TxPolicyRuleVersionV1,
		MinGasPriceNumerator:   1,
		MinGasPriceDenominator: 200,
		MaxOrdinaryTxGas:       20_000_000,
		MaxOrdinaryTxBytes:     256 * 1024,
		MaxDutyTxGasNode:       receiptGas,
		DutyGasCaps: []TxPolicyGasCap{
			{TypeUrl: "/task.v1.MsgReportDataUnavailable", Gas: reportGas},
			{TypeUrl: "/task.v1.MsgSubmitReferenceVerdict", Gas: reportGas},
			{TypeUrl: "/task.v1.MsgSubmitVerifyCommit", Gas: commitGas},
			{TypeUrl: "/task.v1.MsgSubmitVerifyResult", Gas: revealGas},
		},
		MaxExemptTxGasGateway:        30_000_000,
		GatewayQuotaGas:              400_000_000,
		GatewayQuotaRefillBlocks:     900,
		GatewayReserveIntervalBlocks: 4,
		ChallengeQuotaGas:            40_000_000,
		ChallengeQuotaRefillBlocks:   36_000,
		MaxChallengeTxGas:            12_000_000,
		CustodyQuotaGas:              40_000_000,
		CustodyQuotaRefillBlocks:     9_000,
		MaxCustodyTxGas:              10_000_000,
	}
}

// Enabled reports whether blocks enforce the policy.
func (p TxPolicyParamsV1) Enabled() bool { return p.RuleVersion != 0 }

// RequiredFee is the least fee for gas, rounded up. The policy must be enabled.
func (p TxPolicyParamsV1) RequiredFee(gas uint64) sdkmath.Int {
	fee := new(big.Int).Mul(new(big.Int).SetUint64(gas), new(big.Int).SetUint64(p.MinGasPriceNumerator))
	denominator := new(big.Int).SetUint64(p.MinGasPriceDenominator)
	fee.Add(fee, new(big.Int).Sub(denominator, big.NewInt(1)))
	return sdkmath.NewIntFromBigInt(fee.Quo(fee, denominator))
}

// DutyGasCap is the most gas a duty message of this type may request.
func (p TxPolicyParamsV1) DutyGasCap(typeURL string) uint64 {
	if slices.Contains(GatewayDutyMsgTypeURLs, typeURL) {
		return p.MaxExemptTxGasGateway
	}
	for _, limit := range p.DutyGasCaps {
		if limit.TypeUrl == typeURL {
			return limit.Gas
		}
	}
	return p.MaxDutyTxGasNode
}

// Quota returns the size of an allowance, the blocks an empty one takes to
// refill, and the most gas one transaction may take from it.
func (p TxPolicyParamsV1) Quota(kind ProtocolQuotaBucketKind) (capacity, refillBlocks, maxTxGas uint64) {
	switch kind {
	case ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_GATEWAY:
		return p.GatewayQuotaGas, p.GatewayQuotaRefillBlocks, p.MaxExemptTxGasGateway
	case ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_CHALLENGE:
		return p.ChallengeQuotaGas, p.ChallengeQuotaRefillBlocks, p.MaxChallengeTxGas
	case ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_CUSTODY:
		return p.CustodyQuotaGas, p.CustodyQuotaRefillBlocks, p.MaxCustodyTxGas
	}
	return 0, 0, 0
}

// Validate checks one policy by itself.
func (p TxPolicyParamsV1) Validate() error {
	invalid := func(format string, args ...any) error { return ErrInvalidTxPolicy.Wrapf(format, args...) }
	if p.RuleVersion == 0 {
		if p.Size() != 0 {
			return invalid("every field must be zero while rule_version is 0")
		}
		return nil
	}
	if p.RuleVersion != TxPolicyRuleVersionV1 {
		return invalid("rule_version %d is unknown", p.RuleVersion)
	}
	if p.MinGasPriceNumerator == 0 || p.MinGasPriceDenominator == 0 || p.MinGasPriceDenominator > 1_000_000_000 ||
		p.MinGasPriceNumerator > MaxTxPolicyGasPrice*p.MinGasPriceDenominator {
		return invalid("the gas price must be above 0 and at most %d", MaxTxPolicyGasPrice)
	}
	for _, limit := range []struct {
		name             string
		value, low, high uint64
	}{
		{"max_ordinary_tx_gas", p.MaxOrdinaryTxGas, minTxPolicyOrdinaryGas, maxTxPolicyGas},
		{"max_ordinary_tx_bytes", p.MaxOrdinaryTxBytes, minTxPolicyOrdinaryBytes, math.MaxUint32},
		{"max_duty_tx_gas_node", p.MaxDutyTxGasNode, minTxPolicyDutyGas, maxTxPolicyGas},
		{"max_exempt_tx_gas_gateway", p.MaxExemptTxGasGateway, minTxPolicyGatewayGas, maxTxPolicyGas},
		{"gateway_quota_gas", p.GatewayQuotaGas, p.MaxExemptTxGasGateway, maxTxPolicyGas},
		{"gateway_quota_refill_blocks", p.GatewayQuotaRefillBlocks, 1, maxTxPolicyBlocks},
		{"gateway_reserve_interval_blocks", p.GatewayReserveIntervalBlocks, 1, 100},
	} {
		if limit.value < limit.low || limit.value > limit.high {
			return invalid("%s must be between %d and %d, got %d", limit.name, limit.low, limit.high, limit.value)
		}
	}
	for _, kind := range []ProtocolQuotaBucketKind{
		ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_CHALLENGE, ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_CUSTODY,
	} {
		capacity, refill, maxTx := p.Quota(kind)
		if capacity == 0 {
			if refill != 0 || maxTx != 0 {
				return invalid("%s: an allowance of 0 has no refill time and no limit per transaction", kind)
			}
			continue
		}
		if capacity > maxTxPolicyGas || refill == 0 || refill > maxTxPolicyBlocks || maxTx == 0 || maxTx > capacity {
			return invalid("%s: the refill time and the limit per transaction must be positive and fit the allowance", kind)
		}
	}
	for i, limit := range p.DutyGasCaps {
		if !slices.Contains(NodeDutyMsgTypeURLs, limit.TypeUrl) {
			return invalid("duty_gas_caps: %q is not a duty message of a GPU node", limit.TypeUrl)
		}
		if i > 0 && p.DutyGasCaps[i-1].TypeUrl >= limit.TypeUrl {
			return invalid("duty_gas_caps must be sorted, without duplicates")
		}
		if limit.Gas < minTxPolicyDutyGas || limit.Gas > maxTxPolicyGas {
			return invalid("duty_gas_caps: the limit of %s must be at least %d", limit.TypeUrl, minTxPolicyDutyGas)
		}
	}
	for i, url := range p.DisabledExemptTypeUrls {
		if slices.Contains(NodeDutyMsgTypeURLs, url) || slices.Contains(GatewayDutyMsgTypeURLs, url) || slices.Contains(ValidatorDutyMsgTypeURLs, url) {
			return invalid("disabled_exempt_type_urls: %s is a duty message and never needs a fee", url)
		}
		if !slices.Contains(GatewayQuotaMsgTypeURLs, url) && !slices.Contains(ChallengeQuotaMsgTypeURLs, url) &&
			!slices.Contains(CustodyFeeBypassTypeURLs, url) {
			return invalid("disabled_exempt_type_urls: %q has no allowance", url)
		}
		if i > 0 && p.DisabledExemptTypeUrls[i-1] >= url {
			return invalid("disabled_exempt_type_urls must be sorted, without duplicates")
		}
	}
	return nil
}

// ValidateStep checks a change from p to next.
func (p TxPolicyParamsV1) ValidateStep(next TxPolicyParamsV1) error {
	if !p.Enabled() || !next.Enabled() {
		return nil
	}
	// a/b against c/d: compare a*d with b*c.
	product := func(a, b uint64) *big.Int {
		return new(big.Int).Mul(new(big.Int).SetUint64(a), new(big.Int).SetUint64(b))
	}
	step := new(big.Int).SetUint64(MaxTxPolicyPriceStep)
	before := product(p.MinGasPriceNumerator, next.MinGasPriceDenominator)
	after := product(next.MinGasPriceNumerator, p.MinGasPriceDenominator)
	if after.Cmp(new(big.Int).Mul(before, step)) > 0 || before.Cmp(new(big.Int).Mul(after, step)) > 0 {
		return ErrTxPolicyStep.Wrapf("the gas price may change by at most %d times in one update", MaxTxPolicyPriceStep)
	}
	return nil
}

// UsedAt is the part of the allowance still used at height.
func (s ProtocolQuotaState) UsedAt(height, capacity, refillBlocks uint64) uint64 {
	// A height before the row belongs to a chain restarted from an export.
	if refillBlocks == 0 || height < s.UpdatedHeight || height-s.UpdatedHeight >= refillBlocks {
		return 0
	}
	high, low := bits.Mul64(height-s.UpdatedHeight, capacity)
	recovered, _ := bits.Div64(high, low, refillBlocks)
	if recovered >= s.UsedGas {
		return 0
	}
	return s.UsedGas - recovered
}

// ReserveReadyAt is the first height the reserve can be used again.
func (s ProtocolQuotaState) ReserveReadyAt(height, interval uint64) uint64 {
	if s.LastReserveHeight == 0 || s.LastReserveHeight > height {
		return 0
	}
	return s.LastReserveHeight + interval
}

// IsQuotaBucket reports whether kind names an allowance.
func IsQuotaBucket(kind ProtocolQuotaBucketKind) bool {
	return kind >= ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_GATEWAY && kind <= ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_CUSTODY
}

func validateTxPolicyGenesis(gs GenesisState) error {
	if gs.TxPolicy != nil {
		if gs.TxPolicy.Version == 0 {
			return fmt.Errorf("tx_policy.version must be positive")
		}
		if err := gs.TxPolicy.Params.Validate(); err != nil {
			return fmt.Errorf("tx_policy: %w", err)
		}
	} else if len(gs.ProtocolQuotas) != 0 {
		return fmt.Errorf("protocol_quotas need a tx_policy")
	}
	type quota struct {
		kind   ProtocolQuotaBucketKind
		holder string
	}
	seen := make(map[quota]struct{}, len(gs.ProtocolQuotas))
	for _, row := range gs.ProtocolQuotas {
		if !IsQuotaBucket(row.BucketKind) || row.HolderAddress == "" || row.UpdatedHeight == 0 ||
			(row.UsedGas == 0 && row.LastReserveHeight == 0) || row.LastReserveHeight > row.UpdatedHeight ||
			(row.LastReserveHeight != 0 && row.BucketKind != ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_GATEWAY) {
			return fmt.Errorf("the protocol quota of %q is invalid", row.HolderAddress)
		}
		key := quota{row.BucketKind, row.HolderAddress}
		if _, exists := seen[key]; exists {
			return fmt.Errorf("duplicate protocol quota of %s", row.HolderAddress)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// Key prefixes of the policy, which is not a part of HubParamsV2.
var (
	TxPolicyKey      = MustVersionedStorePrefix("tx_policy", CurrentStoreSchemaVersion)
	ProtocolQuotaKey = MustVersionedStorePrefix("tx_protocol_quota", CurrentStoreSchemaVersion)
)
