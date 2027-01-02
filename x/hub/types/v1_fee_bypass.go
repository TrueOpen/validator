package types

import "sort"

// V1 protocol fee exemption (product decision 2026-12-15): on a chain that
// charges fees, the V1 protocol messages the system's own Workers, Verifiers
// and Task Builders send carry no fee. Phase0ParamsV1.fee_bypass_type_urls
// lists the message types the exemption may cover and
// Phase0ParamsV1.max_bypass_gas_per_block bounds the exempt gas one block's
// mempool admits. The ante handler (app/v1_fee_exemption.go) exempts a
// transaction only when every message is listed here AND is one it knows the
// required signer role of, and the signer holds that role.
//
// Their Default* values are unchanged (an empty list: no exemption; 10,000,000
// gas). The Recommended* values below are what a genesis file or a governance
// proposal writes.

// RecommendedV1FeeBypassTypeURLs are the V1 protocol messages a Worker, a
// Verifier or a Task Builder sends in the course of an order, its audit and the
// Builder's bookkeeping. Strictly sorted.
var RecommendedV1FeeBypassTypeURLs = []string{
	"/hub.v1.MsgBatchConfirmModelSupport",
	"/hub.v1.MsgRequestAdmissionCheck",
	"/hub.v1.MsgWithdrawModelSupport",
	"/task.v1.MsgAttestSlowReceipts",
	"/task.v1.MsgBatchAttestMaterialReceipts",
	"/task.v1.MsgBatchSubmitInferReceipts",
	"/task.v1.MsgBatchSubmitVerifyCommit",
	"/task.v1.MsgBatchSubmitVerifyResult",
	"/task.v1.MsgBuilderHeartbeat",
	"/task.v1.MsgClaimDispatchCompensation",
	"/task.v1.MsgCommitProbeBatchRoot",
	"/task.v1.MsgDeclareProbeBatch",
	"/task.v1.MsgRebutDispatchCompensation",
	"/task.v1.MsgRecordDispatch",
	"/task.v1.MsgRegisterAuditMaterial",
	"/task.v1.MsgReportDataUnavailable",
	"/task.v1.MsgReportProbeRefusal",
	"/task.v1.MsgResolveMaterialDispute",
	"/task.v1.MsgRespondDispatchChallenge",
	"/task.v1.MsgRevealProbeTask",
	"/task.v1.MsgSetInfraOutage",
	"/task.v1.MsgSetWorkerServicePause",
	"/task.v1.MsgSubmitInferReceipt",
	"/task.v1.MsgSubmitReferenceVerdict",
	"/task.v1.MsgSubmitSignedMaterialReceipt",
	"/task.v1.MsgSubmitVerifyCommit",
	"/task.v1.MsgSubmitVerifyResult",
}

// CustodyFeeBypassTypeURLs are the messages of the members and the hot operator of
// a custody account. All tokens of a new mainnet are in accounts without a key, so
// whoever signs for them has nothing to pay with. Strictly sorted. A network that
// has custody accounts adds them to its genesis.
var CustodyFeeBypassTypeURLs = []string{
	"/custody.v1.MsgCustodyAcceptCanceller",
	"/custody.v1.MsgCustodyApprove",
	"/custody.v1.MsgCustodyCancel",
	"/custody.v1.MsgCustodyCancelTimelocked",
	"/custody.v1.MsgCustodyDismissFreezeCause",
	"/custody.v1.MsgCustodyHotWithdraw",
	"/custody.v1.MsgCustodyMint",
	"/custody.v1.MsgCustodyPauseIssuance",
	"/custody.v1.MsgCustodyProposeEmergency",
	"/custody.v1.MsgCustodyRemint",
	"/custody.v1.MsgCustodyResolveConvictionReview",
	"/custody.v1.MsgCustodyResolveSettlementReview",
	"/custody.v1.MsgCustodyResumeIssuance",
	"/custody.v1.MsgCustodyReviewPenalties",
	"/custody.v1.MsgCustodySetIssuanceParams",
	"/custody.v1.MsgCustodySetLimits",
	"/custody.v1.MsgCustodySetMembers",
	"/custody.v1.MsgCustodyTransfer",
	"/custody.v1.MsgCustodyVetoEmergency",
	"/custody.v1.MsgCustodyWithdrawEmergency",
}

const (
	// RecommendedV1MaxBypassGasPerBlock bounds the gas_wanted of all exempt
	// transactions one node's mempool admits per block. Beyond it a protocol
	// transaction pays the ordinary fee (its sender falls back to paying).
	RecommendedV1MaxBypassGasPerBlock = uint64(100_000_000)

	// The bounds below have no parameter field yet (a proto request is
	// pending); until they do, the ante handler uses these values. They govern
	// mempool admission (CheckTx) only, never block validity.

	// RecommendedV1FeeBypassMaxTxsPerCortexSignerPerBlock bounds the exempt
	// transactions one Worker or Verifier service address gets admitted per
	// block.
	RecommendedV1FeeBypassMaxTxsPerCortexSignerPerBlock = uint32(16)
	// RecommendedV1FeeBypassMaxTxsPerBuilderSignerPerBlock bounds the exempt
	// transactions one Task Builder service address gets admitted per block.
	RecommendedV1FeeBypassMaxTxsPerBuilderSignerPerBlock = uint32(64)
	// RecommendedV1FeeBypassMaxGasPerCortexTx bounds the gas_wanted of one
	// exempt Worker or Verifier transaction (measured at most ~300,000).
	RecommendedV1FeeBypassMaxGasPerCortexTx = uint64(1_000_000)
	// RecommendedV1FeeBypassMaxGasPerBuilderTx bounds the gas_wanted of one
	// exempt Task Builder transaction (the Builder's own estimate cap; a full
	// 16-entry record needs about 17,000,000).
	RecommendedV1FeeBypassMaxGasPerBuilderTx = uint64(20_000_000)
	// The three bounds below are for the members and hot operators of custody
	// accounts: what one signer may send per block, each transaction with one
	// message, the gas_wanted of a transaction, and that of all of them in a block.
	// The last is apart from max_bypass_gas_per_block, which the duties of nodes and
	// gateways need, and lets a threshold of three act in one block. Urgent messages
	// (custody Keeper.UrgentFor) count in none of the two: each account has a total for
	// them of its threshold times the gas of a transaction, and each signer may send
	// one per block for all accounts together.
	//
	// The largest approval measured is 3,770,000 gas, for a review of 64 penalties of
	// one node with full history rows. A tightening of the limits costs the same
	// however many other proposals are open.
	RecommendedV1FeeBypassMaxTxsPerCustodySignerPerBlock = uint32(1)
	RecommendedV1FeeBypassMaxGasPerCustodyTx             = uint64(10_000_000)
	RecommendedV1MaxCustodyBypassGasPerBlock             = uint64(30_000_000)
	// V1FeeBypassMaxMsgsPerTx bounds the messages of one exempt transaction.
	V1FeeBypassMaxMsgsPerTx = 8
)

// WithV1FeeBypassRecommended adds RecommendedV1FeeBypassTypeURLs to
// fee_bypass_type_urls (keeping any entry already there, such as the bridge
// bootstrap message) and sets max_bypass_gas_per_block to its Recommended
// value. Nothing else changes.
func (p HubParamsV2) WithV1FeeBypassRecommended() HubParamsV2 {
	return p.withFeeBypass(RecommendedV1FeeBypassTypeURLs)
}

// WithCustodyFeeBypass does the same for CustodyFeeBypassTypeURLs.
func (p HubParamsV2) WithCustodyFeeBypass() HubParamsV2 {
	return p.withFeeBypass(CustodyFeeBypassTypeURLs)
}

func (p HubParamsV2) withFeeBypass(added []string) HubParamsV2 {
	seen := make(map[string]struct{}, len(p.Phase0.FeeBypassTypeUrls)+len(added))
	urls := make([]string, 0, len(p.Phase0.FeeBypassTypeUrls)+len(added))
	for _, list := range [][]string{p.Phase0.FeeBypassTypeUrls, added} {
		for _, url := range list {
			if _, dup := seen[url]; !dup {
				seen[url] = struct{}{}
				urls = append(urls, url)
			}
		}
	}
	sort.Strings(urls)
	p.Phase0.FeeBypassTypeUrls = urls
	p.Phase0.MaxBypassGasPerBlock = RecommendedV1MaxBypassGasPerBlock
	return p
}
