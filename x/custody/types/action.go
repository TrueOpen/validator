package types

import (
	"encoding/hex"
	"fmt"
	"unicode/utf8"

	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// Kind is the action kind the content belongs to.
func (a CustodyAction) Kind() CustodyActionKind {
	switch a.Content.(type) {
	case *CustodyAction_Transfer:
		return CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER
	case *CustodyAction_AllocateBootstrap:
		return CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP
	case *CustodyAction_RecallBootstrap:
		return CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP
	case *CustodyAction_ClaimVested:
		return CustodyActionKind_CUSTODY_ACTION_KIND_CLAIM_VESTED
	case *CustodyAction_Beneficiary:
		return CustodyActionKind_CUSTODY_ACTION_KIND_BENEFICIARY
	case *CustodyAction_SetMembers:
		return CustodyActionKind_CUSTODY_ACTION_KIND_SET_MEMBERS
	case *CustodyAction_SetLimits:
		return CustodyActionKind_CUSTODY_ACTION_KIND_SET_LIMITS
	case *CustodyAction_BuilderPayee:
		return CustodyActionKind_CUSTODY_ACTION_KIND_BUILDER_PAYEE
	case *CustodyAction_CancelTimelocked:
		return CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED
	case *CustodyAction_ExpediteUpgrade:
		return CustodyActionKind_CUSTODY_ACTION_KIND_EXPEDITE_UPGRADE
	case *CustodyAction_AcceptCanceller:
		return CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER
	case *CustodyAction_ReviewPenalties:
		return CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES
	case *CustodyAction_ProposeEmergency:
		return CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY
	case *CustodyAction_WithdrawEmergency:
		return CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY
	case *CustodyAction_VetoEmergency:
		return CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY
	case *CustodyAction_Mint:
		return CustodyActionKind_CUSTODY_ACTION_KIND_MINT
	case *CustodyAction_Remint:
		return CustodyActionKind_CUSTODY_ACTION_KIND_REMINT
	case *CustodyAction_ResumeIssuance:
		return CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE
	case *CustodyAction_SetIssuanceParams:
		return CustodyActionKind_CUSTODY_ACTION_KIND_SET_ISSUANCE_PARAMS
	case *CustodyAction_ResolveSettlementReview:
		return CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW
	case *CustodyAction_ResolveConvictionReview:
		return CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW
	case *CustodyAction_DismissFreezeCause:
		return CustodyActionKind_CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE
	default:
		return CustodyActionKind_CUSTODY_ACTION_KIND_UNSPECIFIED
	}
}

// AlwaysAllowed reports whether every account may take an action of this kind.
func AlwaysAllowed(kind CustodyActionKind) bool {
	return kind == CustodyActionKind_CUSTODY_ACTION_KIND_SET_MEMBERS || kind == CustodyActionKind_CUSTODY_ACTION_KIND_SET_LIMITS
}

// ListableActionKind reports whether kind may stand in allowed_actions. The list is
// closed: custody.v1 also has kinds for modules this chain does not have, and no
// account may take those.
func ListableActionKind(kind CustodyActionKind) bool {
	switch kind {
	case CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER,
		CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED,
		CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER,
		CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES,
		CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY,
		CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY,
		CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY:
		return true
	}
	return WorkerReviewActionKind(kind) || IssuanceActionKind(kind)
}

// WorkerReviewActionKind reports whether kind decides what becomes of a Worker or of its
// unpaid orders.
func WorkerReviewActionKind(kind CustodyActionKind) bool {
	switch kind {
	case CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW,
		CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW,
		CustodyActionKind_CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE:
		return true
	}
	return false
}

// IssuanceActionKind reports whether kind creates coins or says how many may be
// created. On every chain only the account IssuerCustodyID may list these.
func IssuanceActionKind(kind CustodyActionKind) bool {
	switch kind {
	case CustodyActionKind_CUSTODY_ACTION_KIND_MINT,
		CustodyActionKind_CUSTODY_ACTION_KIND_REMINT,
		CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE,
		CustodyActionKind_CUSTODY_ACTION_KIND_SET_ISSUANCE_PARAMS:
		return true
	}
	return false
}

// CancelNeedsThreshold reports whether one member is never enough to cancel
// this kind. One member must neither protect its seat nor disable the timelock's
// brake, an emergency upgrade or its refusal, the change of who holds the canceller's
// seat, the review of a penalty or a decision about a Worker, nor keep the mints stopped.
// The keeper adds the changes that tighten the limits.
func CancelNeedsThreshold(kind CustodyActionKind) bool {
	switch kind {
	case CustodyActionKind_CUSTODY_ACTION_KIND_SET_MEMBERS,
		CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED,
		CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER,
		CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES,
		CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY,
		CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY,
		CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY,
		CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE:
		return true
	}
	return WorkerReviewActionKind(kind)
}

// Validate checks the action against the account that would take it.
func (a CustodyAction) Validate(custody Custody) error {
	self := CustodyAddress(custody.Id)
	notSelf := func(field, value string) error {
		address, err := ParseAddress(field, value)
		if err != nil {
			return err
		}
		if address.Equals(self) {
			return fmt.Errorf("%s must not be the custody account", field)
		}
		return nil
	}
	switch a.Kind() {
	case CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER:
		content := a.GetTransfer()
		if err := notSelf("recipient_address", content.RecipientAddress); err != nil {
			return err
		}
		return requirePositive(shared.ParseAmount(content.Amount))
	case CustodyActionKind_CUSTODY_ACTION_KIND_SET_MEMBERS:
		content := a.GetSetMembers()
		return ValidateMembers(content.MemberAddresses, content.Threshold)
	case CustodyActionKind_CUSTODY_ACTION_KIND_SET_LIMITS:
		return a.GetSetLimits().Validate(self, custody.AllowedActions)
	case CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED:
		content := a.GetCancelTimelocked()
		if err := requireID("operation_id", content.OperationId); err != nil {
			return err
		}
		return ValidateReason(content.Reason)
	case CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER:
		return ValidateReason(a.GetAcceptCanceller().Reason)
	case CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES:
		content := a.GetReviewPenalties()
		if err := validateEnum("penalty_kind", int32(content.PenaltyKind), CustodyPenaltyKind_name); err != nil {
			return err
		}
		if err := validateEnum("decision", int32(content.Decision), CustodyPenaltyDecision_name); err != nil {
			return err
		}
		if len(content.PenaltyIds) == 0 || len(content.PenaltyIds) > maxPenaltyIDs {
			return fmt.Errorf("penalty_ids must hold 1-%d ids", maxPenaltyIDs)
		}
		previous := uint64(0)
		for _, id := range content.PenaltyIds {
			if id <= previous {
				return fmt.Errorf("penalty_ids must be positive and ascending without duplicates")
			}
			previous = id
		}
		return ValidateReason(content.Reason)
	case CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY:
		return a.GetProposeEmergency().Upgrade().Validate()
	case CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY:
		content := a.GetWithdrawEmergency()
		return validateEmergency(content.EmergencyId, content.Reason)
	case CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY:
		content := a.GetVetoEmergency()
		return validateEmergency(content.EmergencyId, content.Reason)
	case CustodyActionKind_CUSTODY_ACTION_KIND_MINT:
		content := a.GetMint()
		if _, err := ParseAddress("recipient_address", content.RecipientAddress); err != nil {
			return err
		}
		if err := issuancetypes.ValidateDepositReference(content.DepositReference); err != nil {
			return err
		}
		return requirePositive(shared.ParseAmount(content.Amount))
	case CustodyActionKind_CUSTODY_ACTION_KIND_REMINT:
		content := a.GetRemint()
		if err := requireID("burn_sequence", content.BurnSequence); err != nil {
			return err
		}
		return ValidateReason(content.Reason)
	case CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE:
		return ValidateReason(a.GetResumeIssuance().Reason)
	case CustodyActionKind_CUSTODY_ACTION_KIND_SET_ISSUANCE_PARAMS:
		content := a.GetSetIssuanceParams()
		if err := requireID("expected_version", content.ExpectedVersion); err != nil {
			return err
		}
		return content.Params().Validate()
	case CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW:
		content := a.GetResolveSettlementReview()
		if err := requireID("case_id", content.CaseId); err != nil {
			return err
		}
		if err := validateEnum("decision", int32(content.Decision), CustodySettlementDecision_name); err != nil {
			return err
		}
		if len(content.TaskIds) > maxReviewedOrders {
			return fmt.Errorf("task_ids must hold at most %d ids", maxReviewedOrders)
		}
		previous := ""
		for _, id := range content.TaskIds {
			if _, err := ParseTaskID(id); err != nil {
				return err
			}
			if id <= previous {
				return fmt.Errorf("task_ids must be ascending without duplicates")
			}
			previous = id
		}
		return ValidateReason(content.Reason)
	case CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW:
		content := a.GetResolveConvictionReview()
		if err := requireID("case_id", content.CaseId); err != nil {
			return err
		}
		if err := validateEnum("decision", int32(content.Decision), CustodyConvictionDecision_name); err != nil {
			return err
		}
		return ValidateReason(content.Reason)
	case CustodyActionKind_CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE:
		content := a.GetDismissFreezeCause()
		if _, err := ParseAddress("worker_address", content.WorkerAddress); err != nil {
			return err
		}
		if err := requireID("freeze_id", content.FreezeId); err != nil {
			return err
		}
		if err := validateEnum("cause", int32(content.Cause), CustodyFreezeCause_name); err != nil {
			return err
		}
		if _, err := ParseTaskID(content.TaskId); err != nil {
			return err
		}
		return ValidateReason(content.Reason)
	default:
		return fmt.Errorf("no account of this chain may take an action of kind %s", a.Kind())
	}
}

// Params is the content x/issuance takes.
func (c CustodySetIssuanceParams) Params() issuancetypes.IssuanceParamsV1 {
	return issuancetypes.IssuanceParamsV1{
		SchemaVersion: issuancetypes.ParamsSchemaVersionV1,
		MintLimit:     c.MintLimit, DailyMintLimit: c.DailyMintLimit, MinBurnAmount: c.MinBurnAmount,
	}
}

// Upgrade is the content x/timelock takes. The messages of a wallet hold no message in
// another, so custody.v1 repeats the fields.
func (c CustodyProposeEmergency) Upgrade() timelocktypes.EmergencyUpgradeContentV1 {
	return timelocktypes.EmergencyUpgradeContentV1{
		Name: c.Name, Binaries: c.Binaries, Reference: c.Reference,
		ReplacesName: c.ReplacesName, ReplacesHeight: c.ReplacesHeight, ReplacesInfo: c.ReplacesInfo,
	}
}

func validateEmergency(id uint64, reason string) error {
	if err := requireID("emergency_id", id); err != nil {
		return err
	}
	return ValidateReason(reason)
}

// ValidateReason checks a reason the members publish.
func ValidateReason(reason string) error {
	if len(reason) == 0 || len(reason) > maxReasonBytes || !utf8.ValidString(reason) {
		return fmt.Errorf("reason must be 1-%d bytes of UTF-8", maxReasonBytes)
	}
	return nil
}

// ParseTaskID reads the id of an order in the form of a wallet message, 64 lowercase hex
// digits.
func ParseTaskID(value string) ([]byte, error) {
	raw, err := hex.DecodeString(value)
	if err != nil || len(raw) != shared.Hash32KeySize || hex.EncodeToString(raw) != value {
		return nil, fmt.Errorf("a task_id must be %d lowercase hex digits", 2*shared.Hash32KeySize)
	}
	return raw, nil
}

func requireID(field string, id uint64) error {
	if id == 0 {
		return fmt.Errorf("%s must be positive", field)
	}
	return nil
}

func requirePositive(amount uint64, err error) error {
	if err != nil {
		return err
	}
	return requireID("amount", amount)
}

func validateEnum(field string, value int32, names map[int32]string) error {
	if _, known := names[value]; !known || value == 0 {
		return fmt.Errorf("%s is not known", field)
	}
	return nil
}

// ActionHash knows every kind of custody.v1, also those this chain refuses. It is the
// digest of one proposal under TRUEOPEN_CUSTODY_ACTION_V1, in
// 64 lowercase hex digits. The fields of the content follow the head in
// field-number order.
func ActionHash(chainID string, custodyID, proposalID, memberVersion uint64, action CustodyAction) (string, error) {
	h := &actionHasher{builder: shared.NewCanonicalHashBuilderV1(shared.DomainCustodyActionV1)}
	h.builder.Raw([]byte(chainID))
	h.uint64(custodyID)
	h.uint64(proposalID)
	h.uint64(memberVersion)
	h.enum(int32(action.Kind()))

	switch action.Kind() {
	case CustodyActionKind_CUSTODY_ACTION_KIND_TRANSFER:
		content := action.GetTransfer()
		h.address(content.RecipientAddress)
		h.amount(content.Amount)
	case CustodyActionKind_CUSTODY_ACTION_KIND_ALLOCATE_BOOTSTRAP:
		content := action.GetAllocateBootstrap()
		h.address(content.Address)
		h.enum(int32(content.Role))
		h.amount(content.Amount)
		h.uint64(content.ExpiryDay)
		h.builder.Raw(shared.Uint32BE(content.VerifiedCards))
	case CustodyActionKind_CUSTODY_ACTION_KIND_RECALL_BOOTSTRAP:
		content := action.GetRecallBootstrap()
		h.address(content.Address)
		h.enum(int32(content.Role))
		h.amount(content.Amount)
	case CustodyActionKind_CUSTODY_ACTION_KIND_CLAIM_VESTED:
		h.uint64(action.GetClaimVested().GrantId)
	case CustodyActionKind_CUSTODY_ACTION_KIND_BENEFICIARY:
		content := action.GetBeneficiary()
		h.uint64(content.GrantId)
		h.enum(int32(content.Step))
		h.optionalAddress(content.NewBeneficiaryAddress)
	case CustodyActionKind_CUSTODY_ACTION_KIND_SET_MEMBERS:
		content := action.GetSetMembers()
		h.addresses(content.MemberAddresses)
		h.builder.Raw(shared.Uint32BE(content.Threshold))
	case CustodyActionKind_CUSTODY_ACTION_KIND_SET_LIMITS:
		content := action.GetSetLimits()
		h.amount(content.DailyLimit)
		h.builder.Raw(shared.BoolByte(content.UnlimitedDaily))
		h.uint64(content.DelaySeconds)
		h.uint64(content.ProposalLifetimeSeconds)
		h.optionalAddress(content.HotOperatorAddress)
		h.amount(content.HotDailyLimit)
		h.addresses(content.HotDestinationAddresses)
	case CustodyActionKind_CUSTODY_ACTION_KIND_BUILDER_PAYEE:
		content := action.GetBuilderPayee()
		h.enum(int32(content.Category))
		h.enum(int32(content.Step))
		h.optionalAddress(content.NewPayeeAddress)
	case CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED:
		content := action.GetCancelTimelocked()
		h.uint64(content.OperationId)
		h.builder.Raw([]byte(content.Reason))
	case CustodyActionKind_CUSTODY_ACTION_KIND_EXPEDITE_UPGRADE:
		content := action.GetExpediteUpgrade()
		h.uint64(content.OperationId)
		h.builder.Raw([]byte(content.Reason))
	case CustodyActionKind_CUSTODY_ACTION_KIND_ACCEPT_CANCELLER:
		h.builder.Raw([]byte(action.GetAcceptCanceller().Reason))
	case CustodyActionKind_CUSTODY_ACTION_KIND_REVIEW_PENALTIES:
		content := action.GetReviewPenalties()
		h.enum(int32(content.PenaltyKind))
		h.enum(int32(content.Decision))
		ids := make([][]byte, len(content.PenaltyIds))
		for i, id := range content.PenaltyIds {
			ids[i] = shared.Uint64BE(id)
		}
		h.builder.Nested(shared.CanonicalRepeatedFieldsV1(shared.RawCanonicalFieldsV1(ids...)))
		h.builder.Raw([]byte(content.Reason))
	case CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY:
		content := action.GetProposeEmergency()
		h.builder.Raw([]byte(content.Name))
		h.texts(content.Binaries)
		h.builder.Raw([]byte(content.Reference), []byte(content.ReplacesName))
		h.uint64(content.ReplacesHeight)
		h.builder.Raw([]byte(content.ReplacesInfo))
	case CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY:
		content := action.GetWithdrawEmergency()
		h.uint64(content.EmergencyId)
		h.builder.Raw([]byte(content.Reason))
	case CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY:
		content := action.GetVetoEmergency()
		h.uint64(content.EmergencyId)
		h.builder.Raw([]byte(content.Reason))
	case CustodyActionKind_CUSTODY_ACTION_KIND_MINT:
		content := action.GetMint()
		h.address(content.RecipientAddress)
		h.amount(content.Amount)
		h.builder.Raw([]byte(content.DepositReference))
	case CustodyActionKind_CUSTODY_ACTION_KIND_REMINT:
		content := action.GetRemint()
		h.uint64(content.BurnSequence)
		h.builder.Raw([]byte(content.Reason))
	case CustodyActionKind_CUSTODY_ACTION_KIND_RESUME_ISSUANCE:
		h.builder.Raw([]byte(action.GetResumeIssuance().Reason))
	case CustodyActionKind_CUSTODY_ACTION_KIND_SET_ISSUANCE_PARAMS:
		content := action.GetSetIssuanceParams()
		h.uint64(content.ExpectedVersion)
		h.amount(content.MintLimit)
		h.amount(content.DailyMintLimit)
		h.amount(content.MinBurnAmount)
	case CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_SETTLEMENT_REVIEW:
		content := action.GetResolveSettlementReview()
		h.uint64(content.CaseId)
		h.enum(int32(content.Decision))
		h.texts(content.TaskIds)
		h.builder.Raw([]byte(content.Reason))
	case CustodyActionKind_CUSTODY_ACTION_KIND_RESOLVE_CONVICTION_REVIEW:
		content := action.GetResolveConvictionReview()
		h.uint64(content.CaseId)
		h.enum(int32(content.Decision))
		h.builder.Raw([]byte(content.Reason))
	case CustodyActionKind_CUSTODY_ACTION_KIND_DISMISS_FREEZE_CAUSE:
		content := action.GetDismissFreezeCause()
		h.address(content.WorkerAddress)
		h.uint64(content.FreezeId)
		h.enum(int32(content.Cause))
		h.builder.Raw([]byte(content.TaskId), []byte(content.Reason))
	default:
		return "", fmt.Errorf("the action has no content")
	}
	if h.err != nil {
		return "", h.err
	}
	sum, err := h.builder.Sum()
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum), nil
}

// actionHasher keeps the first error, so the field lists above stay readable.
type actionHasher struct {
	builder *shared.CanonicalHashBuilderV1
	err     error
}

func (h *actionHasher) uint64(value uint64) { h.builder.Raw(shared.Uint64BE(value)) }

func (h *actionHasher) enum(value int32) { h.builder.Raw(shared.EnumBE(uint32(value))) }

func (h *actionHasher) amount(amount shared.Amount) {
	frame, err := shared.CanonicalAmountFrameV1(amount)
	h.keep(err)
	h.builder.Nested(frame)
}

func (h *actionHasher) address(value string) { h.builder.Raw(h.raw(value)) }

func (h *actionHasher) optionalAddress(value string) {
	if value == "" {
		h.builder.Field(shared.OptionalAbsentCanonicalFieldV1())
		return
	}
	h.builder.Field(shared.OptionalPresentCanonicalFieldV1(h.raw(value)))
}

func (h *actionHasher) addresses(values []string) {
	fields := make([][]byte, len(values))
	for i, value := range values {
		fields[i] = h.raw(value)
	}
	h.builder.Nested(shared.CanonicalRepeatedFieldsV1(shared.RawCanonicalFieldsV1(fields...)))
}

func (h *actionHasher) texts(values []string) {
	fields := make([][]byte, len(values))
	for i, value := range values {
		fields[i] = []byte(value)
	}
	h.builder.Nested(shared.CanonicalRepeatedFieldsV1(shared.RawCanonicalFieldsV1(fields...)))
}

func (h *actionHasher) raw(value string) []byte {
	address, err := ParseAddress("address", value)
	h.keep(err)
	return address
}

func (h *actionHasher) keep(err error) {
	if h.err == nil {
		h.err = err
	}
}
