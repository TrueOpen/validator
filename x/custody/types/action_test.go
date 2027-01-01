package types

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/internal/testutil/wirefixture"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// The Wire vectors use the chain's account prefix.
func init() {
	sdk.GetConfig().SetBech32PrefixForAccount("trueopen", "trueopenpub")
}

func readVectors(t *testing.T, name string, into any) {
	t.Helper()
	// The custody vectors live in testdata/custody/v1, beside testdata/v1.
	require.NoError(t, json.Unmarshal(wirefixture.Read(t, "../custody/v1", name), into))
}

// TestActionHashMatchesWire builds every action by hand from the values of the
// Wire vectors in testdata/custody/v1/action_hash_v1.json.
func TestActionHashMatchesWire(t *testing.T) {
	const (
		first  = "trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz"
		second = "trueopen1xvenxvenxvenxvenxvenxvenxvenxven7n5qcc"
		third  = "trueopen1crqu9s7ychrv0jxfet9uenwwelgdr5knutsmxe"
	)
	const (
		propose = CustodyBeneficiaryStep_CUSTODY_BENEFICIARY_STEP_PROPOSE
		accept  = CustodyBeneficiaryStep_CUSTODY_BENEFICIARY_STEP_ACCEPT
	)
	actions := map[string]CustodyAction{
		"transfer": {Content: &CustodyAction_Transfer{Transfer: &CustodyTransfer{RecipientAddress: third, Amount: shared.NewAmount(10_000_000_000_000)}}},
		"allocate_bootstrap": {Content: &CustodyAction_AllocateBootstrap{AllocateBootstrap: &CustodyAllocateBootstrap{
			Address: third, Role: CustodyStakeRole_CUSTODY_STAKE_ROLE_GPU, Amount: shared.NewAmount(300_000_000_000), ExpiryDay: 21_000, VerifiedCards: 4,
		}}},
		"recall_bootstrap": {Content: &CustodyAction_RecallBootstrap{RecallBootstrap: &CustodyRecallBootstrap{
			Address: third, Role: CustodyStakeRole_CUSTODY_STAKE_ROLE_GPU, Amount: shared.NewAmount(300_000_000_000),
		}}},
		"claim_vested":        {Content: &CustodyAction_ClaimVested{ClaimVested: &CustodyClaimVested{GrantId: 1}}},
		"beneficiary_propose": {Content: &CustodyAction_Beneficiary{Beneficiary: &CustodyBeneficiary{GrantId: 1, Step: propose, NewBeneficiaryAddress: third}}},
		"beneficiary_accept":  {Content: &CustodyAction_Beneficiary{Beneficiary: &CustodyBeneficiary{GrantId: 1, Step: accept}}},
		"set_members":         {Content: &CustodyAction_SetMembers{SetMembers: &CustodySetMembers{MemberAddresses: []string{first, second, third}, Threshold: 2}}},
		"set_limits": {Content: &CustodyAction_SetLimits{SetLimits: &CustodyLimits{
			DailyLimit: shared.NewAmount(10_000_000_000_000), DelaySeconds: 172_800, ProposalLifetimeSeconds: 1_209_600,
			HotOperatorAddress: second, HotDailyLimit: shared.NewAmount(10_500_000_000), HotDestinationAddresses: []string{third},
		}}},
		"builder_payee_propose": {Content: &CustodyAction_BuilderPayee{BuilderPayee: &CustodyBuilderPayee{
			Category: CustodyBuilderCategory_CUSTODY_BUILDER_CATEGORY_FOUNDATION, Step: propose, NewPayeeAddress: third,
		}}},
		"cancel_timelocked": {Content: &CustodyAction_CancelTimelocked{CancelTimelocked: &CustodyCancelTimelocked{OperationId: 7, Reason: "wrong recipient"}}},
		"expedite_upgrade":  {Content: &CustodyAction_ExpediteUpgrade{ExpediteUpgrade: &CustodyExpediteUpgrade{OperationId: 7, Reason: "stops a running fault"}}},
		"accept_canceller":  {Content: &CustodyAction_AcceptCanceller{AcceptCanceller: &CustodyAcceptCanceller{Reason: "takes the seat"}}},
		"propose_emergency": {Content: &CustodyAction_ProposeEmergency{ProposeEmergency: &CustodyProposeEmergency{
			Name: "v2.0.1-fix", Reference: "TO-2027-001", ReplacesName: "v2.1.0", ReplacesHeight: 123_456, ReplacesInfo: "notes",
			Binaries: []string{"linux/amd64:" + strings.Repeat("1", 64), "linux/arm64:" + strings.Repeat("2", 64)},
		}}},
		"withdraw_emergency": {Content: &CustodyAction_WithdrawEmergency{WithdrawEmergency: &CustodyWithdrawEmergency{EmergencyId: 3, Reason: "wrong digest"}}},
		"veto_emergency":     {Content: &CustodyAction_VetoEmergency{VetoEmergency: &CustodyVetoEmergency{EmergencyId: 3, Reason: "not built from the source"}}},
		"review_penalties": {Content: &CustodyAction_ReviewPenalties{ReviewPenalties: &CustodyReviewPenalties{
			PenaltyKind: CustodyPenaltyKind_CUSTODY_PENALTY_KIND_CHEAT_EFFECT, Decision: CustodyPenaltyDecision_CUSTODY_PENALTY_DECISION_CANCEL,
			PenaltyIds: []uint64{5, 8}, Reason: "faulty checker release",
		}}},
		"resolve_settlement_review": {Content: &CustodyAction_ResolveSettlementReview{ResolveSettlementReview: &CustodyResolveSettlementReview{
			CaseId: 3, Decision: CustodySettlementDecision_CUSTODY_SETTLEMENT_DECISION_PAY,
			TaskIds: []string{strings.Repeat("1", 64), strings.Repeat("2", 64)}, Reason: "outputs verified",
		}}},
		"resolve_settlement_review_all": {Content: &CustodyAction_ResolveSettlementReview{ResolveSettlementReview: &CustodyResolveSettlementReview{
			CaseId: 3, Decision: CustodySettlementDecision_CUSTODY_SETTLEMENT_DECISION_REFUND, Reason: "no usable output",
		}}},
		"resolve_conviction_review": {Content: &CustodyAction_ResolveConvictionReview{ResolveConvictionReview: &CustodyResolveConvictionReview{
			CaseId: 4, Decision: CustodyConvictionDecision_CUSTODY_CONVICTION_DECISION_DISMISS, Reason: "faulty checker release",
		}}},
		"dismiss_freeze_cause": {Content: &CustodyAction_DismissFreezeCause{DismissFreezeCause: &CustodyDismissFreezeCause{
			WorkerAddress: third, FreezeId: 6, Cause: CustodyFreezeCause_CUSTODY_FREEZE_CAUSE_MATERIAL,
			TaskId: strings.Repeat("1", 64), Reason: "storage outage",
		}}},
		"mint": {Content: &CustodyAction_Mint{Mint: &CustodyMint{
			RecipientAddress: third, Amount: shared.NewAmount(2_500_000_000), DepositReference: "20261228-000123",
		}}},
		"remint":          {Content: &CustodyAction_Remint{Remint: &CustodyRemint{BurnSequence: 42, Reason: "the bank returned the payment"}}},
		"resume_issuance": {Content: &CustodyAction_ResumeIssuance{ResumeIssuance: &CustodyResumeIssuance{Reason: "the deposit list was checked"}}},
		"set_issuance_params": {Content: &CustodyAction_SetIssuanceParams{SetIssuanceParams: &CustodySetIssuanceParams{
			ExpectedVersion: 3, MintLimit: shared.NewAmount(50_000_000_000), DailyMintLimit: shared.NewAmount(200_000_000_000), MinBurnAmount: shared.NewAmount(1_000_000),
		}}},
	}

	var doc struct {
		Domain string `json:"domain"`
		Cases  []struct {
			Name       string `json:"name"`
			ActionHash string `json:"action_hash"`
		} `json:"cases"`
	}
	readVectors(t, "action_hash_v1.json", &doc)
	require.Equal(t, shared.DomainCustodyActionV1, doc.Domain)
	require.Len(t, doc.Cases, len(actions))
	kinds := map[CustodyActionKind]bool{}
	for _, row := range doc.Cases {
		action, ok := actions[row.Name]
		require.True(t, ok, row.Name)
		kinds[action.Kind()] = true
		// Only the first account issues coins, so those vectors are of account 1.
		account := uint64(2)
		if IssuanceActionKind(action.Kind()) {
			account = IssuerCustodyID
		}
		hash, err := ActionHash("trueopen-golden-1", account, 11, 1, action)
		require.NoError(t, err, row.Name)
		require.Equal(t, row.ActionHash, hash, row.Name)

		for _, other := range []func() (string, error){
			func() (string, error) { return ActionHash("trueopen-golden-2", account, 11, 1, action) },
			func() (string, error) { return ActionHash("trueopen-golden-1", account+1, 11, 1, action) },
			func() (string, error) { return ActionHash("trueopen-golden-1", account, 12, 1, action) },
			func() (string, error) { return ActionHash("trueopen-golden-1", account, 11, 2, action) },
		} {
			changed, err := other()
			require.NoError(t, err)
			require.NotEqual(t, hash, changed, row.Name)
		}
	}
	require.Len(t, kinds, len(CustodyActionKind_name)-1, "every kind needs a vector")

	_, err := ActionHash("c", 1, 1, 1, CustodyAction{})
	require.Error(t, err)
	_, err = ActionHash("c", 1, 1, 1, CustodyAction{Content: &CustodyAction_Transfer{Transfer: &CustodyTransfer{RecipientAddress: "x", Amount: shared.NewAmount(1)}}})
	require.Error(t, err)
}

// TestWalletVectorsNameEveryMessage keeps the registered amino names equal to the
// ones wallets sign, and the member order equal to the one they send.
func TestWalletVectorsNameEveryMessage(t *testing.T) {
	var doc struct {
		Cases []struct {
			Name        string `json:"name"`
			MessageType string `json:"message_type"`
			Message     struct {
				Msg0 struct {
					Type  string `json:"type"`
					Value struct {
						MemberAddresses []string `json:"member_addresses"`
						Threshold       uint32   `json:"threshold"`
					} `json:"value"`
				} `json:"msg0"`
			} `json:"message"`
		} `json:"cases"`
	}
	readVectors(t, "wallet_messages_amino_v1.json", &doc)
	signed := map[string]string{}
	for _, row := range doc.Cases {
		signed[row.MessageType] = row.Message.Msg0.Type
		if row.Name == "set_members" {
			require.NoError(t, ValidateMembers(row.Message.Msg0.Value.MemberAddresses, row.Message.Msg0.Value.Threshold))
		}
	}
	registered := map[string]string{}
	for _, registration := range msgRegistrations {
		registered[sdk.MsgTypeURL(registration.message)] = registration.aminoName
	}
	require.Equal(t, signed, registered)
}

// TestIssuanceActionsNeverShareAHash hashes every combination of a few values of every
// field, among them values that would run into each other without framing.
func TestIssuanceActionsNeverShareAHash(t *testing.T) {
	addresses := []string{testAddress(7), testAddress(8)}
	numbers := []uint64{1, 2, 11, 12, 111, 1 << 40}
	texts := []string{"1", "2", "11", "12", "111", "1.2", "1-2"}
	var actions []CustodyAction
	for _, number := range numbers {
		for _, text := range texts {
			for _, address := range addresses {
				actions = append(actions, CustodyAction{Content: &CustodyAction_Mint{Mint: &CustodyMint{
					RecipientAddress: address, Amount: shared.NewAmount(number), DepositReference: text,
				}}})
			}
			actions = append(actions, CustodyAction{Content: &CustodyAction_Remint{Remint: &CustodyRemint{BurnSequence: number, Reason: text}}})
		}
		for _, first := range numbers {
			for _, second := range numbers {
				for _, third := range numbers {
					actions = append(actions, CustodyAction{Content: &CustodyAction_SetIssuanceParams{SetIssuanceParams: &CustodySetIssuanceParams{
						ExpectedVersion: number, MintLimit: shared.NewAmount(first), DailyMintLimit: shared.NewAmount(second), MinBurnAmount: shared.NewAmount(third),
					}}})
				}
			}
		}
	}
	for _, text := range texts {
		actions = append(actions, CustodyAction{Content: &CustodyAction_ResumeIssuance{ResumeIssuance: &CustodyResumeIssuance{Reason: text}}})
	}
	seen := make(map[string]CustodyAction, len(actions))
	for _, action := range actions {
		hash, err := ActionHash("trueopen-golden-1", 1, 11, 1, action)
		require.NoError(t, err)
		other, ok := seen[hash]
		require.False(t, ok, "%v and %v", action, other)
		seen[hash] = action
	}
	require.Len(t, seen, 6*7*2+6*7+6*6*6*6+7)
}

func TestActionValidate(t *testing.T) {
	custody := validCustody()
	limits := custody.Limits
	limits.DelaySeconds = 0
	good := testAddress(7)
	one, zero := shared.NewAmount(1), shared.NewAmount(0)
	transfer := func(to string, amount shared.Amount) isCustodyAction_Content {
		return &CustodyAction_Transfer{Transfer: &CustodyTransfer{RecipientAddress: to, Amount: amount}}
	}
	cancel := func(id uint64, reason string) isCustodyAction_Content {
		return &CustodyAction_CancelTimelocked{CancelTimelocked: &CustodyCancelTimelocked{OperationId: id, Reason: reason}}
	}
	expedite := func(id uint64, reason string) isCustodyAction_Content {
		return &CustodyAction_ExpediteUpgrade{ExpediteUpgrade: &CustodyExpediteUpgrade{OperationId: id, Reason: reason}}
	}
	review := func(kind CustodyPenaltyKind, decision CustodyPenaltyDecision, reason string, ids ...uint64) isCustodyAction_Content {
		return &CustodyAction_ReviewPenalties{ReviewPenalties: &CustodyReviewPenalties{PenaltyKind: kind, Decision: decision, PenaltyIds: ids, Reason: reason}}
	}
	mint := func(to, deposit string, amount shared.Amount) isCustodyAction_Content {
		return &CustodyAction_Mint{Mint: &CustodyMint{RecipientAddress: to, Amount: amount, DepositReference: deposit}}
	}
	params := func(version uint64, limit shared.Amount) isCustodyAction_Content {
		return &CustodyAction_SetIssuanceParams{SetIssuanceParams: &CustodySetIssuanceParams{ExpectedVersion: version, MintLimit: one, DailyMintLimit: limit, MinBurnAmount: one}}
	}
	settle := func(id uint64, decision CustodySettlementDecision, reason string, orders ...string) isCustodyAction_Content {
		return &CustodyAction_ResolveSettlementReview{ResolveSettlementReview: &CustodyResolveSettlementReview{CaseId: id, Decision: decision, TaskIds: orders, Reason: reason}}
	}
	convict := func(id uint64, decision CustodyConvictionDecision, reason string) isCustodyAction_Content {
		return &CustodyAction_ResolveConvictionReview{ResolveConvictionReview: &CustodyResolveConvictionReview{CaseId: id, Decision: decision, Reason: reason}}
	}
	dismiss := func(worker string, freeze uint64, cause CustodyFreezeCause, order, reason string) isCustodyAction_Content {
		return &CustodyAction_DismissFreezeCause{DismissFreezeCause: &CustodyDismissFreezeCause{WorkerAddress: worker, FreezeId: freeze, Cause: cause, TaskId: order, Reason: reason}}
	}
	orders := make([]string, 65)
	for i := range orders {
		orders[i] = fmt.Sprintf("%064x", i)
	}
	many := make([]uint64, 65)
	for i := range many {
		many[i] = uint64(i) + 1
	}
	for name, tc := range map[string]struct {
		content isCustodyAction_Content
		ok      bool
	}{
		"nothing":                     {nil, false},
		"transfer":                    {transfer(good, one), true},
		"transfer nothing":            {transfer(good, zero), false},
		"transfer without an amount":  {transfer(good, shared.Amount{}), false},
		"transfer to itself":          {transfer(custody.Address, one), false},
		"transfer to nobody":          {transfer("", one), false},
		"cancel":                      {cancel(1, strings.Repeat("r", 256)), true},
		"cancel without a reason":     {cancel(1, ""), false},
		"cancel with a long reason":   {cancel(1, strings.Repeat("r", 257)), false},
		"cancel with broken text":     {cancel(1, "\xff"), false},
		"cancel without an operation": {cancel(0, "r"), false},
		"expedite":                    {expedite(1, "r"), false},
		"claim":                       {&CustodyAction_ClaimVested{ClaimVested: &CustodyClaimVested{GrantId: 1}}, false},
		"allocate": {&CustodyAction_AllocateBootstrap{AllocateBootstrap: &CustodyAllocateBootstrap{
			Address: good, Role: CustodyStakeRole_CUSTODY_STAKE_ROLE_GPU, Amount: one, ExpiryDay: 1,
		}}, false},
		"accept":                           {&CustodyAction_AcceptCanceller{AcceptCanceller: &CustodyAcceptCanceller{Reason: "r"}}, true},
		"accept without a reason":          {&CustodyAction_AcceptCanceller{AcceptCanceller: &CustodyAcceptCanceller{}}, false},
		"propose emergency":                {&CustodyAction_ProposeEmergency{ProposeEmergency: &CustodyProposeEmergency{Name: "fix", Reference: "TO-1", Binaries: []string{"linux/amd64:" + strings.Repeat("a", 64)}}}, true},
		"propose an empty emergency":       {&CustodyAction_ProposeEmergency{ProposeEmergency: &CustodyProposeEmergency{}}, false},
		"withdraw emergency":               {&CustodyAction_WithdrawEmergency{WithdrawEmergency: &CustodyWithdrawEmergency{EmergencyId: 1, Reason: "r"}}, true},
		"withdraw without an id":           {&CustodyAction_WithdrawEmergency{WithdrawEmergency: &CustodyWithdrawEmergency{Reason: "r"}}, false},
		"withdraw without a reason":        {&CustodyAction_WithdrawEmergency{WithdrawEmergency: &CustodyWithdrawEmergency{EmergencyId: 1}}, false},
		"veto emergency":                   {&CustodyAction_VetoEmergency{VetoEmergency: &CustodyVetoEmergency{EmergencyId: 1, Reason: "r"}}, true},
		"veto without an id":               {&CustodyAction_VetoEmergency{VetoEmergency: &CustodyVetoEmergency{Reason: "r"}}, false},
		"veto without a reason":            {&CustodyAction_VetoEmergency{VetoEmergency: &CustodyVetoEmergency{EmergencyId: 1}}, false},
		"review":                           {review(1, 1, "r", 1, 2), true},
		"review of most penalties":         {review(2, 2, "r", many[:64]...), true},
		"review of too many penalties":     {review(2, 2, "r", many...), false},
		"review of nothing":                {review(1, 1, "r"), false},
		"review of id zero":                {review(1, 1, "r", 0), false},
		"review of one penalty twice":      {review(1, 1, "r", 2, 2), false},
		"review out of order":              {review(1, 1, "r", 2, 1), false},
		"review without a kind":            {review(0, 1, "r", 1), false},
		"review of an unknown kind":        {review(3, 1, "r", 1), false},
		"review without a decision":        {review(1, 0, "r", 1), false},
		"review with an unknown answer":    {review(1, 3, "r", 1), false},
		"review without a reason":          {review(1, 1, "", 1), false},
		"settle all":                       {settle(1, 3, "r"), true},
		"settle most orders":               {settle(1, 1, "r", orders[:64]...), true},
		"settle too many orders":           {settle(1, 1, "r", orders...), false},
		"settle case zero":                 {settle(0, 1, "r"), false},
		"settle without a decision":        {settle(1, 0, "r"), false},
		"settle with an unknown decision":  {settle(1, 4, "r"), false},
		"settle without a reason":          {settle(1, 1, ""), false},
		"settle an order twice":            {settle(1, 1, "r", orders[1], orders[1]), false},
		"settle out of order":              {settle(1, 1, "r", orders[2], orders[1]), false},
		"settle a short id":                {settle(1, 1, "r", orders[1][2:]), false},
		"settle an id in upper case":       {settle(1, 1, "r", strings.Repeat("A", 64)), false},
		"settle an id with a prefix":       {settle(1, 1, "r", "0x"+orders[1][2:]), false},
		"convict":                          {convict(1, 1, "r"), true},
		"convict in case zero":             {convict(0, 1, "r"), false},
		"convict without a decision":       {convict(1, 0, "r"), false},
		"convict with an unknown decision": {convict(1, 3, "r"), false},
		"convict without a reason":         {convict(1, 1, ""), false},
		"dismiss a cause":                  {dismiss(good, 1, 4, orders[1], "r"), true},
		"dismiss for nobody":               {dismiss("", 1, 4, orders[1], "r"), false},
		"dismiss in freeze zero":           {dismiss(good, 0, 4, orders[1], "r"), false},
		"dismiss without a cause":          {dismiss(good, 1, 0, orders[1], "r"), false},
		"dismiss an unknown cause":         {dismiss(good, 1, 5, orders[1], "r"), false},
		"dismiss without an order":         {dismiss(good, 1, 4, "", "r"), false},
		"dismiss without a reason":         {dismiss(good, 1, 4, orders[1], ""), false},
		"members above the bound": {&CustodyAction_SetMembers{SetMembers: &CustodySetMembers{
			MemberAddresses: make([]string, MaxMembers+1), Threshold: 1,
		}}, false},
		"mint":                         {mint(good, "IN-1", one), true},
		"mint nothing":                 {mint(good, "IN-1", zero), false},
		"mint without an amount":       {mint(good, "IN-1", shared.Amount{}), false},
		"mint for nobody":              {mint("", "IN-1", one), false},
		"mint without a deposit":       {mint(good, "", one), false},
		"mint for a deposit in lower":  {mint(good, "in-1", one), false},
		"remint":                       {&CustodyAction_Remint{Remint: &CustodyRemint{BurnSequence: 1, Reason: "r"}}, true},
		"remint without a burn":        {&CustodyAction_Remint{Remint: &CustodyRemint{Reason: "r"}}, false},
		"remint without a reason":      {&CustodyAction_Remint{Remint: &CustodyRemint{BurnSequence: 1}}, false},
		"resume":                       {&CustodyAction_ResumeIssuance{ResumeIssuance: &CustodyResumeIssuance{Reason: "r"}}, true},
		"resume without a reason":      {&CustodyAction_ResumeIssuance{ResumeIssuance: &CustodyResumeIssuance{}}, false},
		"issuance limits":              {params(1, zero), true},
		"issuance limits of version 0": {params(0, zero), false},
		"issuance limits left out":     {params(1, shared.Amount{}), false},
		"limits without a delay":       {&CustodyAction_SetLimits{SetLimits: &limits}, false},
		"limits":                       {&CustodyAction_SetLimits{SetLimits: &custody.Limits}, true},
	} {
		t.Run(name, func(t *testing.T) {
			err := CustodyAction{Content: tc.content}.Validate(custody)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
