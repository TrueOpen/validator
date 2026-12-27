package types

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestWhitelistEntryValidate(t *testing.T) {
	valid := func() WhitelistEntry {
		return WhitelistEntry{
			ModelId: bytes.Repeat([]byte{1}, 32), ProfileVersion: 1, StandardSpecHash: bytes.Repeat([]byte{2}, 32),
			MinPoolStake: shared.NewAmount(1), MinEntities: 1, CapMultiplierBps: 1,
			Status: WhitelistStatus_WHITELIST_STATUS_ACTIVE, ReferenceUnitPrice: shared.NewAmount(1), ReferenceQuantity: 1,
		}
	}
	require.NoError(t, valid().Validate())
	for name, mutate := range map[string]func(*WhitelistEntry){
		"short model id":        func(e *WhitelistEntry) { e.ModelId = e.ModelId[1:] },
		"zero model id":         func(e *WhitelistEntry) { e.ModelId = make([]byte, 32) },
		"no version":            func(e *WhitelistEntry) { e.ProfileVersion = 0 },
		"no spec hash":          func(e *WhitelistEntry) { e.StandardSpecHash = nil },
		"zero stake":            func(e *WhitelistEntry) { e.MinPoolStake = shared.NewAmount(0) },
		"non-canonical stake":   func(e *WhitelistEntry) { e.MinPoolStake.AtomicUnits = "01" },
		"no entities":           func(e *WhitelistEntry) { e.MinEntities = 0 },
		"too many entities":     func(e *WhitelistEntry) { e.MinEntities = MaxModelGateMembers + 1 },
		"no multiplier":         func(e *WhitelistEntry) { e.CapMultiplierBps = 0 },
		"multiplier too large":  func(e *WhitelistEntry) { e.CapMultiplierBps = maxCapMultiplierBps + 1 },
		"no status":             func(e *WhitelistEntry) { e.Status = 0 },
		"unknown status":        func(e *WhitelistEntry) { e.Status = 3 },
		"no reference price":    func(e *WhitelistEntry) { e.ReferenceUnitPrice = shared.NewAmount(0) },
		"no reference quantity": func(e *WhitelistEntry) { e.ReferenceQuantity = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			entry := valid()
			mutate(&entry)
			require.Error(t, entry.Validate())
		})
	}
}
