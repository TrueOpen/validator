package app

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/cosmos/cosmos-sdk/codec"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

// amountsOf lists every amount of a message by its path.
func amountsOf(t *testing.T, cdc codec.JSONCodec, message proto.Message) map[string]string {
	raw, err := cdc.MarshalJSON(message)
	require.NoError(t, err)
	var root any
	require.NoError(t, json.Unmarshal(raw, &root))
	found := map[string]string{}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			if units, ok := value["atomic_units"].(string); ok {
				found[path] = units
				return
			}
			for name, field := range value {
				walk(path+"."+name, field)
			}
		case []any:
			for i, item := range value {
				walk(fmt.Sprintf("%s[%d]", path, i), item)
			}
		}
	}
	walk("", root)
	return found
}

// Every amount a chain with the native token starts with, in uto1. An amount that is
// added later has to be priced here.
func TestNativeGenesisAmounts(t *testing.T) {
	cdc := newTestApp(t).appCodec
	hub, err := NativeHubParams(hubtypes.DefaultHubParams())
	require.NoError(t, err)
	require.NoError(t, hub.Validate())
	require.Equal(t, map[string]string{
		".bridge.initial_inbound_limit_per_epoch":        "1000000000",
		".bridge.initial_outbound_limit_per_epoch":       "1000000000",
		".treasury.treasury_spend_limit_per_epoch":       "1050000000000",
		".treasury.treasury_spend_limit_per_proposal":    "1050000000000",
		".treasury.treasury_spend_limit_per_recipient":   "1050000000000",
		".bridge.bridge_limit_hard_max":                  "1000000000000",
		".economics.model_registration_deposit":          "0",
		".economics.treasury_annual_spend_cap":           "210000000000000",
		".economics.treasury_large_spend_amount":         "0",
		".phase0.epoch_block_reward":                     "0",
		".reward.min_claim_amount":                       "1050",
		".reward.order_value_bucket_boundaries[0]":       "1050",
		".reward.p30_bootstrap_order_value_floor":        "1050",
		".service.min_task_liability":                    "15750000",
		".service.service_bond_min_initial":              "1050000000",
		".service.worker_bond_floor_by_tier[0].min_bond": "120000000000",
		".service.worker_bond_floor_by_tier[1].min_bond": "180000000000",
		".service.worker_bond_floor_by_tier[2].min_bond": "250000000000",
		".service.worker_bond_floor_by_tier[3].min_bond": "300000000000",
		".service.worker_bond_floor_by_tier[4].min_bond": "300000000000",
		".treasury.model_profile_registration_fee":       "1000000000",
		".treasury.profile_version_update_fee":           "1050000000",
	}, amountsOf(t, cdc, &hub))

	defaults := tasktypes.DefaultTaskParams()
	untouched := amountsOf(t, cdc, &defaults)
	task, err := NativeTaskParams(defaults)
	require.NoError(t, err)
	require.NoError(t, task.Validate())
	require.Equal(t, untouched, amountsOf(t, cdc, &defaults), "the defaults of the chain stay")
	require.Equal(t, map[string]string{
		".challenge.challenge_open_bond":                         "0",
		".dispatch.builder_compensation_account_min_balance":     "1050000000",
		".dispatch.dispatch_fault_penalty_by_kind[0].amount":     "10500000",
		".dispatch.prefill_compensation_by_model_tier[0].amount": "1050000",
		".dispatch.prefill_compensation_by_model_tier[1].amount": "2100000",
		".dispatch.prefill_compensation_by_model_tier[2].amount": "4200000",
		".dispatch.prefill_compensation_by_model_tier[3].amount": "8400000",
		".dispatch.prefill_compensation_by_model_tier[4].amount": "16800000",
		".dispatch.dispatch_fault_penalty_by_kind[1].amount":     "10500000",
		".dispatch.dispatch_fault_penalty_by_kind[2].amount":     "10500000",
		".dispatch.dispatch_fault_penalty_by_kind[3].amount":     "10500000",
		".dispatch.dispatch_fault_penalty_by_kind[4].amount":     "10500000",
		".fee.max_reimbursement_per_task":                        "0",
		".fee.max_reimbursement_per_tx":                          "0",
		".isolated_session.isolated_session_admin_reserve":       "0",
		".session.session_min_prefund":                           "1050",
		".fee.renewal_max_amount":                                "3000000000",
		".verification.audit_pool_auto_topup_max_per_block":      "525000000000",
		".verification.audit_pool_target_reserve":                "5250000000000",
		".verification.audit_pool_treasury_min_reserve":          "10500000000000",
		".verification.default_floor_tier_amount":                "105000000000",
	}, amountsOf(t, cdc, &task))
}
