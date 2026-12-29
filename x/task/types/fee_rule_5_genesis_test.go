package types

import (
	"bytes"
	"testing"

	"github.com/cosmos/cosmos-sdk/types/bech32"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// The genesis of a settled fee rule 5 task is checked against its budget, its
// basis and its Verifier payouts.
func TestFeeRule5GenesisCrossChecks(t *testing.T) {
	address := func(tag byte) string {
		encoded, err := bech32.ConvertAndEncode("trueopen", bytes.Repeat([]byte{tag}, 20))
		require.NoError(t, err)
		return encoded
	}
	hash := func(tag byte) []byte { return bytes.Repeat([]byte{tag}, Hash32Len) }
	rates := FeeRuleV5Rates{InQuotaBps: 600, OverQuotaBps: 2_100, GatewayBps: 25, ValidatorBps: 25, VerifyShareBps: 200}
	build := func() GenesisState {
		split, err := FeeRuleV5Split(100_000_000, 40_000_000, rates)
		require.NoError(t, err)
		zero := shared.NewAmount(0)
		return GenesisState{
			TaskBudgets: []TaskBudgetState{{
				TaskId: hash(1), FeeRuleVersion: TaskFeeRuleVersionV5, WorkerMax: shared.NewAmount(98_000_000), VerifyMax: shared.NewAmount(2_000_000),
				VerifyRatioBpsSnapshot: 200, RoutingFeePayee: address(2), FeeInQuotaBpsSnapshot: 600, FeeOverQuotaBpsSnapshot: 2_100,
				GatewayFeeBpsSnapshot: 25, ValidatorFeeBpsSnapshot: 25, ProtocolFeeMax: shared.NewAmount(21_000_000),
				ChannelAddress: address(3), QuotaReserved: shared.NewAmount(40_000_000), QuotaDay: 20_000,
			}},
			TaskSettlements: []TaskSettlementState{{
				TaskId: hash(1), FeeRuleVersion: TaskFeeRuleVersionV5, WorkerGross: shared.NewAmount(split.Inference), WorkerMaintenance: zero,
				WorkerNet: shared.NewAmount(split.Inference), MaintenanceFee: zero, ComputeAmount: shared.NewAmount(split.Gross),
				InQuotaAmount: shared.NewAmount(split.InQuota), FeeInQuotaBps: 600, FeeOverQuotaBps: 2_100, ProtocolFee: shared.NewAmount(split.TotalFee),
				GatewayFeeBps: 25, GatewayFeePayee: address(2), GatewayFee: shared.NewAmount(split.Gateway), ValidatorFeeBps: 25,
				ValidatorFee: shared.NewAmount(split.Validator), TreasuryFee: shared.NewAmount(split.Treasury), VerifyShareBps: 200,
				VerifyPoolAmount: shared.NewAmount(split.Verify), ChannelAddress: address(3), EmissionAmount: shared.NewAmount(split.Gross), EmissionDay: 20_000,
			}},
			FeeRule_5: &FeeRule5GenesisState{DispatchBases: []TaskDispatchBasisState{{
				TaskId: hash(1), Kind: DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN, AnchorTaskIdOrZero32: make([]byte, Hash32Len),
			}}},
		}
	}
	check := func(gs GenesisState) error {
		for _, budget := range gs.TaskBudgets {
			if err := ValidateTaskBudgetFeeRule(budget); err != nil {
				return err
			}
		}
		for _, settlement := range gs.TaskSettlements {
			if err := ValidateTaskSettlementFeeRule(settlement); err != nil {
				return err
			}
		}
		return validateFeeRule5Genesis(gs)
	}
	require.NoError(t, check(build()))
	for name, change := range map[string]func(*GenesisState){
		"no basis": func(gs *GenesisState) { gs.FeeRule_5 = nil },
		"basis twice": func(gs *GenesisState) {
			gs.FeeRule_5.DispatchBases = append(gs.FeeRule_5.DispatchBases, gs.FeeRule_5.DispatchBases[0])
		},
		"renewal without anchor": func(gs *GenesisState) {
			gs.FeeRule_5.DispatchBases[0].Kind = DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL
		},
		"renewal whose anchor is gone": func(gs *GenesisState) {
			gs.FeeRule_5.DispatchBases[0].Kind = DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL
			gs.FeeRule_5.DispatchBases[0].AnchorTaskIdOrZero32 = hash(9)
		},
		"basis of fee rule 3":   func(gs *GenesisState) { gs.TaskBudgets = nil },
		"other gateway":         func(gs *GenesisState) { gs.TaskSettlements[0].GatewayFeePayee = address(9) },
		"other channel":         func(gs *GenesisState) { gs.TaskSettlements[0].ChannelAddress = address(9) },
		"more quota than held":  func(gs *GenesisState) { gs.TaskBudgets[0].QuotaReserved = shared.NewAmount(39_999_999) },
		"quota without channel": func(gs *GenesisState) { gs.TaskBudgets[0].ChannelAddress = "" },
		"fee maximum":           func(gs *GenesisState) { gs.TaskBudgets[0].ProtocolFeeMax = shared.NewAmount(20_999_999) },
		"treasury one short":    func(gs *GenesisState) { gs.TaskSettlements[0].TreasuryFee = shared.NewAmount(14_499_999) },
		"pool one short":        func(gs *GenesisState) { gs.TaskSettlements[0].VerifyPoolAmount = shared.NewAmount(1_999_999) },
		"gateway fee elsewhere": func(gs *GenesisState) {
			gs.TaskAuditMetas = []TaskAuditMetaState{{TaskId: hash(1), GatewayShareRule: UnsubmittedGatewayShareSecurityFund}}
		},
		"emission without its day": func(gs *GenesisState) { gs.TaskSettlements[0].EmissionDay = 0 },
		"unbooked cash malformed":  func(gs *GenesisState) { gs.FeeRule_5.UnbookedValidatorCash = shared.Amount{AtomicUnits: "-1"} },
		"emission above compute":   func(gs *GenesisState) { gs.TaskSettlements[0].EmissionAmount = shared.NewAmount(100_000_001) },
		"unreported order of no task": func(gs *GenesisState) {
			gs.FeeRule_5.UnreportedOrders = []UnreportedOrderState{{TaskId: hash(7), ComputeAmount: shared.NewAmount(1)}}
		},
		"unreported order twice": func(gs *GenesisState) {
			gs.FeeRule_5.UnreportedOrders = []UnreportedOrderState{{TaskId: hash(1), ComputeAmount: shared.NewAmount(1), FirstFailedTime: 1}, {TaskId: hash(1), ComputeAmount: shared.NewAmount(1), FirstFailedTime: 1}}
		},
		"unreported order without an amount": func(gs *GenesisState) { gs.FeeRule_5.UnreportedOrders = []UnreportedOrderState{{TaskId: hash(1)}} },
		"unreported order without a time": func(gs *GenesisState) {
			gs.FeeRule_5.UnreportedOrders = []UnreportedOrderState{{TaskId: hash(1), ComputeAmount: shared.NewAmount(1)}}
		},
		"unreported fee of nobody": func(gs *GenesisState) {
			gs.FeeRule_5.UnreportedOrders = []UnreportedOrderState{{TaskId: hash(1), ComputeAmount: shared.NewAmount(1), FirstFailedTime: 1, CheckerFees: []UnreportedCheckerFeeV1{{Amount: shared.NewAmount(1)}}}}
		},
		"claw-back above paid": func(gs *GenesisState) {
			gs.FeeRule_5.ImmediatePaid = []ImmediatePaidState{{WorkerAddress: address(4), Amount: shared.NewAmount(1), ClawedBack: shared.NewAmount(2)}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			gs := build()
			change(&gs)
			require.Error(t, check(gs))
		})
	}
}
