package types

import (
	"encoding/hex"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClaimLimitsAreHashedOnlyWhenSet(t *testing.T) {
	base := len(canonicalDispatchParamsFields(DefaultTaskParams().Dispatch))
	for _, set := range []func(*DispatchParamsV1){
		func(p *DispatchParamsV1) { p.UnbondingClaimExclusionHeight = 7 },
		func(p *DispatchParamsV1) { p.WorkerClaimWindowBlocks = 7 },
		func(p *DispatchParamsV1) { p.MaxWorkerClaimsPerWindow = 7 },
	} {
		p := DefaultTaskParams().Dispatch
		set(&p)
		require.Len(t, canonicalDispatchParamsFields(p), base+3)
	}
}

func TestClaimLimitsValidation(t *testing.T) {
	claimWindow := DefaultDispatchParams().DispatchCompensationClaimWindowBlocks
	for name, tc := range map[string]struct {
		height, window uint64
		count          uint32
		valid          bool
	}{
		"off":                          {valid: true},
		"all set":                      {height: 1, window: claimWindow, count: MaxWorkerClaimsPerWindowLimit, valid: true},
		"window alone":                 {window: 1},
		"count alone":                  {count: 1},
		"window over the claim window": {window: claimWindow + 1, count: 1},
		"count over its bound":         {window: 1, count: MaxWorkerClaimsPerWindowLimit + 1},
		"height out of range":          {height: ^uint64(0)},
	} {
		p := DefaultTaskParams()
		p.Dispatch.UnbondingClaimExclusionHeight, p.Dispatch.WorkerClaimWindowBlocks, p.Dispatch.MaxWorkerClaimsPerWindow = tc.height, tc.window, tc.count
		err := validateDispatchParams(p.Dispatch, p.Session)
		require.Equal(t, tc.valid, err == nil, "%s: %v", name, err)
	}
}

func TestUnbondingClaimExclusionHeight(t *testing.T) {
	require.False(t, DispatchParamsV1{}.UnbondingClaimExclusionOn(5))
	p := DispatchParamsV1{UnbondingClaimExclusionHeight: 5}
	require.False(t, p.UnbondingClaimExclusionOn(4))
	require.True(t, p.UnbondingClaimExclusionOn(5))
}

// No two choices of the Dispatch fields that are hashed only when set give the same
// params hash, all set to one value: the frame carries no field numbers. The fields
// are found by their effect on the frame, so a new one is covered, and has to be
// added to the expected list.
func TestOptionalDispatchFieldsNeverShareAHash(t *testing.T) {
	base := DefaultTaskParams()
	framed := len(canonicalDispatchParamsFields(base.Dispatch))
	set := func(p *DispatchParamsV1, index int) bool {
		field := reflect.ValueOf(p).Elem().Field(index)
		if !field.IsZero() && (field.Kind() != reflect.Slice || field.Len() != 0) {
			return false
		}
		switch field.Kind() {
		case reflect.Uint32, reflect.Uint64:
			field.SetUint(7)
		case reflect.Slice:
			field.Set(reflect.MakeSlice(field.Type(), 1, 1))
			if element := field.Index(0); element.Kind() == reflect.Pointer {
				element.Set(reflect.New(element.Type().Elem()))
			}
		default:
			return false
		}
		return true
	}
	var optional []int
	var names []string
	for index := 0; index < reflect.TypeOf(base.Dispatch).NumField(); index++ {
		p := base.Dispatch
		if set(&p, index) && len(canonicalDispatchParamsFields(p)) != framed {
			optional = append(optional, index)
			names = append(names, reflect.TypeOf(p).Field(index).Name)
		}
	}
	require.Equal(t, []string{
		"AcceptExpiryBlocks", "WorkerRecordWindowBlocks", "FullWalkHeight", "InputAttestationSchedule",
		"UnbondingClaimExclusionHeight", "WorkerClaimWindowBlocks", "MaxWorkerClaimsPerWindow",
		"MaxOmissionPenaltiesPerOrder", "MaxOmissionCompensationsPerOrder",
	}, names)
	seen := map[string][]string{}
	for choice := 0; choice < 1<<len(optional); choice++ {
		params := base
		var chosen []string
		for i, index := range optional {
			if choice&(1<<i) != 0 {
				require.True(t, set(&params.Dispatch, index))
				chosen = append(chosen, names[i])
			}
		}
		hash := hex.EncodeToString(taskParamsHashUncheckedForTest(t, taskParamsGoldenChainID, 1, params))
		require.NotContains(t, seen, hash, "%v and %v", seen[hash], chosen)
		seen[hash] = chosen
	}
	require.Len(t, seen, 1<<len(optional))
}

func TestOmissionLimitsHaveAnUpperBound(t *testing.T) {
	for _, tc := range []struct {
		penalties, compensations uint32
		valid                    bool
	}{
		{0, 0, true},
		{1, 0, true},
		{0, 1, true},
		{MaxOmissionChargesPerOrderLimit, MaxOmissionChargesPerOrderLimit, true},
		{MaxOmissionChargesPerOrderLimit + 1, 0, false},
		{0, MaxOmissionChargesPerOrderLimit + 1, false},
	} {
		params := DefaultTaskParams()
		params.Dispatch.MaxOmissionPenaltiesPerOrder, params.Dispatch.MaxOmissionCompensationsPerOrder = tc.penalties, tc.compensations
		if err := params.Validate(); tc.valid {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, "max_omission_penalties_per_order")
		}
	}
}
