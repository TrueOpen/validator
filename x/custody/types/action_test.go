package types

import (
	"encoding/json"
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
		hash, err := ActionHash("trueopen-golden-1", 2, 11, 1, action)
		require.NoError(t, err, row.Name)
		require.Equal(t, row.ActionHash, hash, row.Name)

		for _, other := range []func() (string, error){
			func() (string, error) { return ActionHash("trueopen-golden-2", 2, 11, 1, action) },
			func() (string, error) { return ActionHash("trueopen-golden-1", 3, 11, 1, action) },
			func() (string, error) { return ActionHash("trueopen-golden-1", 2, 12, 1, action) },
			func() (string, error) { return ActionHash("trueopen-golden-1", 2, 11, 2, action) },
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

func TestActionValidate(t *testing.T) {
	custody := validCustody()
	limits := custody.Limits
	limits.DelaySeconds = 0
	good := testAddress(7)
	one, zero := shared.NewAmount(1), shared.NewAmount(0)
	const (
		gpu     = CustodyStakeRole_CUSTODY_STAKE_ROLE_GPU
		propose = CustodyBeneficiaryStep_CUSTODY_BENEFICIARY_STEP_PROPOSE
		accept  = CustodyBeneficiaryStep_CUSTODY_BENEFICIARY_STEP_ACCEPT
		team    = CustodyBuilderCategory_CUSTODY_BUILDER_CATEGORY_TEAM
	)
	transfer := func(to string, amount shared.Amount) isCustodyAction_Content {
		return &CustodyAction_Transfer{Transfer: &CustodyTransfer{RecipientAddress: to, Amount: amount}}
	}
	allocate := func(to string, role CustodyStakeRole, amount shared.Amount, day uint64) isCustodyAction_Content {
		return &CustodyAction_AllocateBootstrap{AllocateBootstrap: &CustodyAllocateBootstrap{Address: to, Role: role, Amount: amount, ExpiryDay: day}}
	}
	recall := func(role CustodyStakeRole, amount shared.Amount) isCustodyAction_Content {
		return &CustodyAction_RecallBootstrap{RecallBootstrap: &CustodyRecallBootstrap{Address: good, Role: role, Amount: amount}}
	}
	beneficiary := func(grant uint64, step CustodyBeneficiaryStep, next string) isCustodyAction_Content {
		return &CustodyAction_Beneficiary{Beneficiary: &CustodyBeneficiary{GrantId: grant, Step: step, NewBeneficiaryAddress: next}}
	}
	payee := func(category CustodyBuilderCategory, step CustodyBeneficiaryStep, next string) isCustodyAction_Content {
		return &CustodyAction_BuilderPayee{BuilderPayee: &CustodyBuilderPayee{Category: category, Step: step, NewPayeeAddress: next}}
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
	many := make([]uint64, 65)
	for i := range many {
		many[i] = uint64(i) + 1
	}
	for name, tc := range map[string]struct {
		content isCustodyAction_Content
		ok      bool
	}{
		"nothing":                    {nil, false},
		"transfer":                   {transfer(good, one), true},
		"transfer nothing":           {transfer(good, zero), false},
		"transfer without an amount": {transfer(good, shared.Amount{}), false},
		"transfer to itself":         {transfer(custody.Address, one), false},
		"transfer to nobody":         {transfer("", one), false},
		"allocate":                   {allocate(good, gpu, one, 1), true},
		"allocate zero extends":      {allocate(good, gpu, zero, 1), true},
		"allocate to several cards": {&CustodyAction_AllocateBootstrap{AllocateBootstrap: &CustodyAllocateBootstrap{
			Address: good, Role: gpu, Amount: one, ExpiryDay: 1, VerifiedCards: 4,
		}}, true},
		"cards of a gateway": {&CustodyAction_AllocateBootstrap{AllocateBootstrap: &CustodyAllocateBootstrap{
			Address: good, Role: CustodyStakeRole_CUSTODY_STAKE_ROLE_GATEWAY, Amount: one, ExpiryDay: 1, VerifiedCards: 1,
		}}, false},
		"allocate without a day":        {allocate(good, gpu, one, 0), false},
		"allocate without a role":       {allocate(good, 0, one, 1), false},
		"allocate to an unknown role":   {allocate(good, 5, one, 1), false},
		"recall":                        {recall(gpu, one), true},
		"recall nothing":                {recall(gpu, zero), false},
		"claim":                         {&CustodyAction_ClaimVested{ClaimVested: &CustodyClaimVested{GrantId: 1}}, true},
		"claim without a grant":         {&CustodyAction_ClaimVested{ClaimVested: &CustodyClaimVested{}}, false},
		"propose beneficiary":           {beneficiary(1, propose, good), true},
		"propose no beneficiary":        {beneficiary(1, propose, ""), false},
		"propose itself as beneficiary": {beneficiary(1, propose, custody.Address), false},
		"accept beneficiary":            {beneficiary(1, accept, ""), true},
		"accept with an address":        {beneficiary(1, accept, good), false},
		"beneficiary without a step":    {beneficiary(1, 0, good), false},
		"beneficiary without a grant":   {beneficiary(0, accept, ""), false},
		"propose payee":                 {payee(team, propose, good), true},
		"accept payee":                  {payee(team, accept, ""), true},
		"payee without a category":      {payee(0, propose, good), false},
		"payee of an unknown category":  {payee(4, propose, good), false},
		"cancel":                        {cancel(1, strings.Repeat("r", 256)), true},
		"cancel without a reason":       {cancel(1, ""), false},
		"cancel with a long reason":     {cancel(1, strings.Repeat("r", 257)), false},
		"cancel with broken text":       {cancel(1, "\xff"), false},
		"cancel without an operation":   {cancel(0, "r"), false},
		"expedite":                      {expedite(1, "r"), true},
		"expedite without a reason":     {expedite(1, ""), false},
		"expedite without an operation": {expedite(0, "r"), false},
		"accept":                        {&CustodyAction_AcceptCanceller{AcceptCanceller: &CustodyAcceptCanceller{Reason: "r"}}, true},
		"accept without a reason":       {&CustodyAction_AcceptCanceller{AcceptCanceller: &CustodyAcceptCanceller{}}, false},
		"propose emergency":             {&CustodyAction_ProposeEmergency{ProposeEmergency: &CustodyProposeEmergency{Name: "fix", Reference: "TO-1", Binaries: []string{"linux/amd64:" + strings.Repeat("a", 64)}}}, true},
		"propose an empty emergency":    {&CustodyAction_ProposeEmergency{ProposeEmergency: &CustodyProposeEmergency{}}, false},
		"withdraw emergency":            {&CustodyAction_WithdrawEmergency{WithdrawEmergency: &CustodyWithdrawEmergency{EmergencyId: 1, Reason: "r"}}, true},
		"withdraw without an id":        {&CustodyAction_WithdrawEmergency{WithdrawEmergency: &CustodyWithdrawEmergency{Reason: "r"}}, false},
		"withdraw without a reason":     {&CustodyAction_WithdrawEmergency{WithdrawEmergency: &CustodyWithdrawEmergency{EmergencyId: 1}}, false},
		"veto emergency":                {&CustodyAction_VetoEmergency{VetoEmergency: &CustodyVetoEmergency{EmergencyId: 1, Reason: "r"}}, true},
		"veto without an id":            {&CustodyAction_VetoEmergency{VetoEmergency: &CustodyVetoEmergency{Reason: "r"}}, false},
		"veto without a reason":         {&CustodyAction_VetoEmergency{VetoEmergency: &CustodyVetoEmergency{EmergencyId: 1}}, false},
		"review":                        {review(1, 1, "r", 1, 2), true},
		"review of most penalties":      {review(2, 2, "r", many[:64]...), true},
		"review of too many penalties":  {review(2, 2, "r", many...), false},
		"review of nothing":             {review(1, 1, "r"), false},
		"review of id zero":             {review(1, 1, "r", 0), false},
		"review of one penalty twice":   {review(1, 1, "r", 2, 2), false},
		"review out of order":           {review(1, 1, "r", 2, 1), false},
		"review without a kind":         {review(0, 1, "r", 1), false},
		"review of an unknown kind":     {review(3, 1, "r", 1), false},
		"review without a decision":     {review(1, 0, "r", 1), false},
		"review with an unknown answer": {review(1, 3, "r", 1), false},
		"review without a reason":       {review(1, 1, "", 1), false},
		"members above the bound": {&CustodyAction_SetMembers{SetMembers: &CustodySetMembers{
			MemberAddresses: make([]string, MaxMembers+1), Threshold: 1,
		}}, false},
		"limits without a delay": {&CustodyAction_SetLimits{SetLimits: &limits}, false},
		"limits":                 {&CustodyAction_SetLimits{SetLimits: &custody.Limits}, true},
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
