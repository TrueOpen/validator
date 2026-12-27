package types

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	upgradetypes "cosmossdk.io/x/upgrade/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
)

// The rules of an emergency upgrade. They are constants, so that no vote and no
// parameter can make the lane easier.
const (
	// EmergencyFoundationCustodyID is the custody account of the foundation, which alone
	// proposes. It equals custodytypes.FoundationCustodyID.
	EmergencyFoundationCustodyID = uint64(3)
	// EmergencyMinFoundationMembers and EmergencyMinFoundationThreshold are what that
	// account needs on a mainnet.
	EmergencyMinFoundationMembers   = 5
	EmergencyMinFoundationThreshold = uint32(3)

	// EmergencySigningSeconds is how long the validators may take to agree.
	EmergencySigningSeconds = uint64(24 * 60 * 60)
	// EmergencyMinSigners is the fewest validators that have to agree, however few
	// there are.
	EmergencyMinSigners = 3
	// EmergencyMaxTimesSigned is how often one validator may agree to one proposal.
	EmergencyMaxTimesSigned = uint32(3)

	// The wait after enough validators agreed. The time and the blocks both have to
	// pass: while the chain stands still no block passes, so a halt does not use the
	// wait up. The blocks are 1.5 per second.
	EmergencyWaitSeconds          = uint64(12 * 60 * 60)
	EmergencyWaitBlocks           = uint64(64_800)
	EmergencySameGroupWaitSeconds = uint64(48 * 60 * 60)
	EmergencySameGroupWaitBlocks  = uint64(259_200)

	// EmergencyPreparationBlocks is the distance from the plan to the upgrade.
	EmergencyPreparationBlocks = uint64(9_000)

	// EmergencyCooldownSeconds follows a refusal and a proposal too few agreed to.
	EmergencyCooldownSeconds = uint64(24 * 60 * 60)
	// EmergencyMaxRecentProposals is the most proposals in EmergencyProposalPeriodSeconds.
	EmergencyMaxRecentProposals    = 3
	EmergencyProposalPeriodSeconds = uint64(24 * 60 * 60)
	// EmergencyMaxRefusals is how many refused binaries are remembered.
	EmergencyMaxRefusals = 32

	maxEmergencyBinaries          = 8
	maxEmergencyPlatformBytes     = 32
	maxEmergencyValidators        = 10_000
	digestHexBytes                = 64
	maxEmergencyFinishReasonBytes = 256
)

var (
	emergencyWord     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	emergencyPlatform = regexp.MustCompile(`^[a-z0-9]+(/[a-z0-9]+){1,2}$`)
)

// EmergencyLaneOpen reports whether this chain has the lane. A mainnet always has it.
func (p TimelockParamsV1) EmergencyLaneOpen(chainID string) bool {
	return p.EmergencyLaneEnabled || shieldtypes.RequiresMainnetSafeguards(chainID)
}

// Validate checks the fields alone.
func (c EmergencyUpgradeContentV1) Validate() error {
	// "." and ".." would be paths to whoever makes a directory of the name.
	if !emergencyWord.MatchString(c.Name) || strings.Trim(c.Name, ".") == "" {
		return fmt.Errorf("name must be 1-64 characters of A-Z, a-z, 0-9, -, _ and .")
	}
	if !emergencyWord.MatchString(c.Reference) {
		return fmt.Errorf("reference must be the number of a notice, 1-64 characters of A-Z, a-z, 0-9, -, _ and .")
	}
	if len(c.Binaries) == 0 || len(c.Binaries) > maxEmergencyBinaries {
		return fmt.Errorf("binaries must hold 1-%d entries", maxEmergencyBinaries)
	}
	previous := ""
	for i, binary := range c.Binaries {
		platform, digest, _ := strings.Cut(binary, ":")
		if len(platform) > maxEmergencyPlatformBytes || !emergencyPlatform.MatchString(platform) || !isDigest(digest) {
			return fmt.Errorf("binaries[%d] must be a platform, as in linux/amd64, a colon and 64 lowercase hex digits", i)
		}
		if platform <= previous {
			return fmt.Errorf("binaries must be in ascending order with one entry per platform")
		}
		previous = platform
	}
	if c.ReplacesName == "" {
		if c.ReplacesHeight != 0 || c.ReplacesInfo != "" {
			return fmt.Errorf("replaces_height and replaces_info need replaces_name")
		}
		return nil
	}
	if c.ReplacesHeight == 0 || !shared.IsBlockHeightV1(c.ReplacesHeight) {
		return fmt.Errorf("replaces_height is not a height")
	}
	if !utf8.ValidString(c.ReplacesName) || !utf8.ValidString(c.ReplacesInfo) {
		return fmt.Errorf("the replaced plan is not UTF-8")
	}
	if c.ReplacesName == c.Name {
		return fmt.Errorf("the upgrade must not have the name of the plan it replaces")
	}
	return nil
}

func isDigest(text string) bool {
	raw, err := hex.DecodeString(text)
	return err == nil && len(text) == digestHexBytes && hex.EncodeToString(raw) == text
}

// ReplacedPlan is the plan the upgrade takes the place of.
func (c EmergencyUpgradeContentV1) ReplacedPlan() (upgradetypes.Plan, bool) {
	return upgradetypes.Plan{Name: c.ReplacesName, Height: int64(c.ReplacesHeight), Info: c.ReplacesInfo}, c.ReplacesName != ""
}

// Hash is the digest under TRUEOPEN_EMERGENCY_UPGRADE_V1 that the validators agree to.
func (c EmergencyUpgradeContentV1) Hash(chainID string, id uint64) (string, error) {
	return emergencyDigest(shared.NewCanonicalHashBuilderV1(shared.DomainEmergencyUpgradeV1).
		Raw([]byte(chainID), shared.Uint64BE(id), shared.Uint64BE(EmergencyFoundationCustodyID), []byte(c.Name)).
		Nested(c.binariesFrame()).
		Raw([]byte(c.Reference), []byte(c.ReplacesName), shared.Uint64BE(c.ReplacesHeight), []byte(c.ReplacesInfo)))
}

// ProgramHash is the digest under TRUEOPEN_EMERGENCY_PROGRAM_V1. It leaves out all that
// can change while the binaries stay the same.
func (c EmergencyUpgradeContentV1) ProgramHash() (string, error) {
	return emergencyDigest(shared.NewCanonicalHashBuilderV1(shared.DomainEmergencyProgramV1).
		Raw([]byte(c.Name)).Nested(c.binariesFrame()))
}

func (c EmergencyUpgradeContentV1) binariesFrame() shared.CanonicalFrameV1 {
	elements := make([][]byte, len(c.Binaries))
	for i, binary := range c.Binaries {
		elements[i] = []byte(binary)
	}
	return shared.CanonicalRepeatedFieldsV1(shared.RawCanonicalFieldsV1(elements...))
}

func emergencyDigest(builder *shared.CanonicalHashBuilderV1) (string, error) {
	sum, err := builder.Sum()
	return hex.EncodeToString(sum), err
}

// Open reports whether the proposal still takes the only place there is.
func (e *EmergencyUpgrade) Open() bool {
	return e != nil && (e.Status == EmergencyStatus_EMERGENCY_STATUS_SIGNING || e.Status == EmergencyStatus_EMERGENCY_STATUS_PLANNED)
}

// Plan is the plan of x/upgrade of a planned emergency upgrade. The info names the
// proposal, so that no other plan is taken for it, and has no address to download from.
func (e EmergencyUpgrade) Plan() upgradetypes.Plan {
	return upgradetypes.Plan{
		Name: e.Content.Name, Height: int64(e.PlannedHeight),
		Info: fmt.Sprintf("emergency upgrade %d %s", e.Id, e.ContentHash),
	}
}

// Wait is how long the canceller has to refuse the upgrade, in seconds and in blocks.
func (e EmergencyUpgrade) Wait() (seconds, blocks uint64) {
	if e.SameGroup {
		return EmergencySameGroupWaitSeconds, EmergencySameGroupWaitBlocks
	}
	return EmergencyWaitSeconds, EmergencyWaitBlocks
}

// EmergencySeat is a custody account that has a part in the lane.
type EmergencySeat struct {
	CustodyID     uint64
	Address       string
	Members       []string
	Threshold     uint32
	MemberVersion uint64
}

// SameGroup reports whether the canceller cannot refuse without members of the
// foundation. The chain compares addresses only: it cannot see that two belong to one
// person.
func SameGroup(canceller, foundation EmergencySeat) bool {
	if canceller.CustodyID == foundation.CustodyID {
		return true
	}
	others := 0
	for _, member := range canceller.Members {
		if !slices.Contains(foundation.Members, member) {
			others++
		}
	}
	return uint64(others) < uint64(canceller.Threshold)
}

// EmergencyValidator is one validator that has not left.
type EmergencyValidator struct {
	// Account address of the operator.
	Address string
	// Active is false while it is jailed.
	Active bool
	Power  uint64
}

// CountEmergency counts who agrees. A validator counts only while it is active. The
// number that has to agree goes by the larger of the numbers of validators at the
// proposal and now, jailed ones included, so that nobody can lower it by getting others
// jailed. The power has to be above two thirds too, or too few blocks would be signed
// after the upgrade.
func (e EmergencyUpgrade) CountEmergency(validators []EmergencyValidator) EmergencyTally {
	active := make(map[string]uint64, len(validators))
	tally := EmergencyTally{}
	for _, validator := range validators {
		tally.TotalPower += validator.Power
		if validator.Active {
			active[validator.Address] = validator.Power
		}
	}
	for _, signer := range e.Signers {
		if power, counts := active[signer.ValidatorAddress]; counts && signer.Signed {
			tally.Agreed++
			tally.AgreedPower += power
		}
	}
	all := max(uint64(e.ValidatorCount), uint64(len(validators)))
	tally.Needed = uint32(max(all*2/3+1, EmergencyMinSigners))
	// CometBFT keeps the total power below 2^60, so the products fit.
	tally.Enough = tally.Agreed >= tally.Needed && tally.AgreedPower*3 > tally.TotalPower*2
	return tally
}

// Validate checks a stored state.
func (s *EmergencyLaneState) Validate() error {
	if s == nil {
		return nil
	}
	if s.NextId == 0 {
		return fmt.Errorf("next_id must be positive")
	}
	if len(s.RecentProposalTimes) > EmergencyMaxRecentProposals || !slices.IsSorted(s.RecentProposalTimes) {
		return fmt.Errorf("recent_proposal_times must be at most %d, oldest first", EmergencyMaxRecentProposals)
	}
	if len(s.Refusals) > EmergencyMaxRefusals {
		return fmt.Errorf("at most %d refusals are kept", EmergencyMaxRefusals)
	}
	for i, refusal := range s.Refusals {
		if refusal.EmergencyId == 0 || refusal.EmergencyId >= s.NextId || !isDigest(refusal.ProgramHash) {
			return fmt.Errorf("refusals[%d] is invalid", i)
		}
	}
	if s.Latest == nil {
		return nil
	}
	if s.Latest.Id == 0 || s.Latest.Id != s.NextId-1 {
		return fmt.Errorf("latest: id must be the one before next_id")
	}
	if err := s.Latest.validate(); err != nil {
		return fmt.Errorf("latest: %w", err)
	}
	return nil
}

func (e EmergencyUpgrade) validate() error {
	if err := e.Content.Validate(); err != nil {
		return err
	}
	if !isDigest(e.ContentHash) {
		return fmt.Errorf("content_hash must be 64 lowercase hex digits")
	}
	if _, known := EmergencyStatus_name[int32(e.Status)]; !known || e.Status == EmergencyStatus_EMERGENCY_STATUS_UNSPECIFIED {
		return fmt.Errorf("status is invalid")
	}
	if e.ProposedTime == 0 || e.ProposedHeight == 0 {
		return fmt.Errorf("proposed_time and proposed_height must be positive")
	}
	if e.Open() != (e.FinishedHeight == 0) || e.Open() != (e.FinishReason == "") || len(e.FinishReason) > maxEmergencyFinishReasonBytes {
		return fmt.Errorf("the finish fields do not match the status")
	}
	if len(e.Signers) == 0 || len(e.Signers) > maxEmergencyValidators || uint64(len(e.Signers)) > uint64(e.ValidatorCount) {
		return fmt.Errorf("signers must hold 1-validator_count validators")
	}
	previous := ""
	for i, signer := range e.Signers {
		if _, err := shared.CanonicalBech32Address("validator_address", signer.ValidatorAddress); err != nil {
			return fmt.Errorf("signers[%d]: %w", i, err)
		}
		if signer.ValidatorAddress <= previous {
			return fmt.Errorf("signers must be in ascending order without duplicates")
		}
		if signer.TimesSigned > EmergencyMaxTimesSigned || (signer.Signed && signer.TimesSigned == 0) {
			return fmt.Errorf("signers[%d]: times_signed is invalid", i)
		}
		previous = signer.ValidatorAddress
	}
	waiting := e.AgreedHeight != 0
	if waiting != (e.AgreedTime != 0) || waiting != (e.CancellerAddress != "") {
		return fmt.Errorf("the agreed fields must be set together")
	}
	planned := e.PlannedHeight != 0
	if !shared.IsBlockHeightV1(e.PlannedHeight) || (planned && !waiting) ||
		(e.Status == EmergencyStatus_EMERGENCY_STATUS_SIGNING && planned) ||
		((e.Status == EmergencyStatus_EMERGENCY_STATUS_PLANNED || e.Status == EmergencyStatus_EMERGENCY_STATUS_EXECUTED) && !planned) {
		return fmt.Errorf("planned_height does not match the status")
	}
	return nil
}
