package types

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/internal/testutil/wirefixture"
)

func emergencyContent() EmergencyUpgradeContentV1 {
	return EmergencyUpgradeContentV1{
		Name: "v2.0.1-fix", Reference: "TO-2027-001",
		Binaries: []string{"linux/amd64:" + strings.Repeat("1", 64), "linux/arm64:" + strings.Repeat("2", 64)},
	}
}

func TestEmergencyDigestsMatchWire(t *testing.T) {
	var document struct {
		Cases []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(wirefixture.Read(t, "../timelock/v1", "emergency_upgrade_v1.json"), &document))
	content, replacing := emergencyContent(), emergencyContent()
	replacing.ReplacesName, replacing.ReplacesHeight, replacing.ReplacesInfo = "v2.1.0", 123_456, "notes"
	digests := map[string]func() (string, error){
		"content":           func() (string, error) { return content.Hash("trueopen-golden-1", 3) },
		"content_replacing": func() (string, error) { return replacing.Hash("trueopen-golden-1", 3) },
		"program":           replacing.ProgramHash,
	}
	require.Len(t, document.Cases, len(digests))
	for _, row := range document.Cases {
		digest, err := digests[row.Name]()
		require.NoError(t, err)
		require.Equal(t, row.Digest, digest, row.Name)
	}
}

func TestEmergencyContent(t *testing.T) {
	digest := strings.Repeat("a", 64)
	for name, tc := range map[string]struct {
		change func(*EmergencyUpgradeContentV1)
		ok     bool
	}{
		"as it is":                {func(*EmergencyUpgradeContentV1) {}, true},
		"longest name":            {func(c *EmergencyUpgradeContentV1) { c.Name = strings.Repeat("n", 64) }, true},
		"name too long":           {func(c *EmergencyUpgradeContentV1) { c.Name = strings.Repeat("n", 65) }, false},
		"no name":                 {func(c *EmergencyUpgradeContentV1) { c.Name = "" }, false},
		"name with a space":       {func(c *EmergencyUpgradeContentV1) { c.Name = "a b" }, false},
		"name with a slash":       {func(c *EmergencyUpgradeContentV1) { c.Name = "../a" }, false},
		"name of a directory":     {func(c *EmergencyUpgradeContentV1) { c.Name = ".." }, false},
		"no reference":            {func(c *EmergencyUpgradeContentV1) { c.Reference = "" }, false},
		"reference with a link":   {func(c *EmergencyUpgradeContentV1) { c.Reference = "https://example.com" }, false},
		"no binaries":             {func(c *EmergencyUpgradeContentV1) { c.Binaries = nil }, false},
		"three parts":             {func(c *EmergencyUpgradeContentV1) { c.Binaries = []string{"linux/arm/v7:" + digest} }, true},
		"a link":                  {func(c *EmergencyUpgradeContentV1) { c.Binaries = []string{"https://example.com/a:" + digest} }, false},
		"no platform":             {func(c *EmergencyUpgradeContentV1) { c.Binaries = []string{":" + digest} }, false},
		"no digest":               {func(c *EmergencyUpgradeContentV1) { c.Binaries = []string{"linux/amd64"} }, false},
		"short digest":            {func(c *EmergencyUpgradeContentV1) { c.Binaries = []string{"linux/amd64:" + digest[1:]} }, false},
		"digest in capitals":      {func(c *EmergencyUpgradeContentV1) { c.Binaries = []string{"linux/amd64:" + strings.ToUpper(digest)} }, false},
		"platforms out of order":  {func(c *EmergencyUpgradeContentV1) { c.Binaries[0], c.Binaries[1] = c.Binaries[1], c.Binaries[0] }, false},
		"one platform twice":      {func(c *EmergencyUpgradeContentV1) { c.Binaries[1] = "linux/amd64:" + digest }, false},
		"height without a plan":   {func(c *EmergencyUpgradeContentV1) { c.ReplacesHeight = 1 }, false},
		"info without a plan":     {func(c *EmergencyUpgradeContentV1) { c.ReplacesInfo = "i" }, false},
		"plan without a height":   {func(c *EmergencyUpgradeContentV1) { c.ReplacesName = "p" }, false},
		"plan":                    {func(c *EmergencyUpgradeContentV1) { c.ReplacesName, c.ReplacesHeight = "p", 1 }, true},
		"height above int64":      {func(c *EmergencyUpgradeContentV1) { c.ReplacesName, c.ReplacesHeight = "p", math.MaxInt64+1 }, false},
		"plan with the same name": {func(c *EmergencyUpgradeContentV1) { c.ReplacesName, c.ReplacesHeight = c.Name, 1 }, false},
		"plan that is not text":   {func(c *EmergencyUpgradeContentV1) { c.ReplacesName, c.ReplacesHeight = "\xff", 1 }, false},
	} {
		content := emergencyContent()
		tc.change(&content)
		require.Equal(t, tc.ok, content.Validate() == nil, name)
	}
}

func TestEmergencyState(t *testing.T) {
	validator := sdk.AccAddress(make([]byte, 20)).String()
	valid := func() *EmergencyLaneState {
		return &EmergencyLaneState{
			NextId: 3, RecentProposalTimes: []uint64{4, 5}, Refusals: []EmergencyRefusalV1{{EmergencyId: 1, ProgramHash: strings.Repeat("a", 64)}},
			Latest: &EmergencyUpgrade{
				Id: 2, Content: emergencyContent(), ContentHash: strings.Repeat("b", 64), Status: EmergencyStatus_EMERGENCY_STATUS_SIGNING,
				ProposedTime: 5, ProposedHeight: 5, ValidatorCount: 1, Signers: []EmergencySignerV1{{ValidatorAddress: validator, Signed: true, TimesSigned: 1}},
			},
		}
	}
	require.NoError(t, valid().Validate())
	require.NoError(t, (*EmergencyLaneState)(nil).Validate())
	for want, change := range map[string]func(*EmergencyLaneState){
		"next_id must be positive":              func(s *EmergencyLaneState) { s.NextId = 0 },
		"the one before next_id":                func(s *EmergencyLaneState) { s.Latest.Id = 1 },
		"recent_proposal_times":                 func(s *EmergencyLaneState) { s.RecentProposalTimes = []uint64{5, 4} },
		"refusals[0]":                           func(s *EmergencyLaneState) { s.Refusals[0].EmergencyId = 3 },
		"at most 32 refusals":                   func(s *EmergencyLaneState) { s.Refusals = make([]EmergencyRefusalV1, 33) },
		"binaries":                              func(s *EmergencyLaneState) { s.Latest.Content.Binaries = nil },
		"content_hash":                          func(s *EmergencyLaneState) { s.Latest.ContentHash = "b" },
		"status is invalid":                     func(s *EmergencyLaneState) { s.Latest.Status = 9 },
		"proposed_time":                         func(s *EmergencyLaneState) { s.Latest.ProposedHeight = 0 },
		"the finish fields":                     func(s *EmergencyLaneState) { s.Latest.FinishedHeight = 9 },
		"signers must hold":                     func(s *EmergencyLaneState) { s.Latest.ValidatorCount = 0 },
		"signers[0]: invalid validator_address": func(s *EmergencyLaneState) { s.Latest.Signers[0].ValidatorAddress = "x" },
		"signers[0]: times_signed":              func(s *EmergencyLaneState) { s.Latest.Signers[0].TimesSigned = 0 },
		"the agreed fields":                     func(s *EmergencyLaneState) { s.Latest.AgreedHeight = 6 },
		"planned_height does not match":         func(s *EmergencyLaneState) { s.Latest.PlannedHeight = 6 },
		"ascending order without duplicates": func(s *EmergencyLaneState) {
			s.Latest.ValidatorCount, s.Latest.Signers = 2, append(s.Latest.Signers, s.Latest.Signers[0])
		},
	} {
		state := valid()
		change(state)
		require.ErrorContains(t, state.Validate(), want)
	}
}

func TestANewMainnetHasNoEmergencyUpgrade(t *testing.T) {
	genesis := DefaultGenesis()
	genesis.Params.CancellerAddress = sdk.AccAddress(make([]byte, 20)).String()
	require.NoError(t, genesis.ValidateMainnetGenesis())
	genesis.Emergency = &EmergencyLaneState{NextId: 1}
	require.ErrorContains(t, genesis.ValidateMainnetGenesis(), "emergency")
}
