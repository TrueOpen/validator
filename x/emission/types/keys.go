package types

import (
	"cosmossdk.io/collections"

	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	ModuleName = "emission"
	StoreKey   = ModuleName

	// GovModuleName duplicates the gov module name to avoid an import cycle.
	GovModuleName = "gov"

	// The emission module account is the only account that may mint uto1. It
	// also holds matured rewards until they are claimed.

	// VestingModuleName holds the locked genesis allocations.
	VestingModuleName = "vesting"
	// OverflowVaultModuleName is the sealed vault for overflow, forfeited and
	// expired rewards.
	OverflowVaultModuleName = "overflow_vault"
	// ValidatorCashModuleName collects the validators' part of order fees.
	ValidatorCashModuleName = "validator_cash_pool"

	// NativeDenom is the base denomination of TO1.
	NativeDenom = shared.NativeDenom
)

// Store prefixes. Every number is assigned here once; a prefix marked
// "reserved" has no collection yet.
var (
	ParamsKey             = collections.NewPrefix(0)
	ParamsMetaKey         = collections.NewPrefix(1)
	NextParamsKey         = collections.NewPrefix(2)
	NextParamsMetaKey     = collections.NewPrefix(3)
	NextValidatorFloorKey = collections.NewPrefix(4)
	MintLedgerKey         = collections.NewPrefix(5)

	// 16-39: daily ledger (day_store.go).
	BucketKey              = collections.NewPrefix(16)
	OverflowVaultKey       = collections.NewPrefix(17)
	DayRecordsPrefix       = collections.NewPrefix(18)
	DayModelFlowsPrefix    = collections.NewPrefix(19)
	DayPayeeWeightsPrefix  = collections.NewPrefix(20)
	DayDispatchFlowsPrefix = collections.NewPrefix(21)
	DayModelSamplesPrefix  = collections.NewPrefix(22)
	DayPayerSamplesPrefix  = collections.NewPrefix(23)
	BuilderPayeesPrefix    = collections.NewPrefix(24)

	RewardBalancesPrefix        = collections.NewPrefix(25)
	RewardSweepsPrefix          = collections.NewPrefix(26)
	ValidatorDayRewardsPrefix   = collections.NewPrefix(27)
	RewardClaimCursorsPrefix    = collections.NewPrefix(28)
	ValidatorCashPoolKey        = collections.NewPrefix(29)
	ValidatorCashBalancesPrefix = collections.NewPrefix(30)
	// 31-39 reserved for the daily ledger: days by payee.

	// 40-47: genesis allocations (vesting_store.go).
	VestingGrantsPrefix = collections.NewPrefix(40)
	// 41-47 reserved: beneficiary index.

	// 48-63: admission of models (whitelist_store.go).
	WhitelistPrefix     = collections.NewPrefix(48)
	SubsidyPayersPrefix = collections.NewPrefix(49)
	// PendingWhitelistPrefix holds the entries that wait for their effective day.
	PendingWhitelistPrefix = collections.NewPrefix(50)
	// 51-63 reserved: pool samples of the day.
)
