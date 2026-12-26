package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"
	collcodec "cosmossdk.io/collections/codec"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
)

var (
	vestingByBeneficiaryPrefix = collections.NewPrefix(41)
	beneficiaryChangesPrefix   = collections.NewPrefix(42)
	beneficiaryChangeWindowKey = collections.NewPrefix(43)
)

type uint64Pair = collections.Pair[uint64, uint64]

// VestingStore holds the locked genesis allocations by grant id.
type VestingStore struct {
	VestingGrants collections.Map[uint64, types.VestingGrant]
	// VestingByBeneficiary indexes the grants by the address bytes of their
	// current beneficiary. It is rebuilt at genesis and not exported.
	VestingByBeneficiary collections.KeySet[collections.Pair[[]byte, uint64]]
	// BeneficiaryChanges holds, for each grant with a proposed beneficiary, the
	// UNIX seconds the proposal can be accepted from and expires at.
	BeneficiaryChanges collections.Map[uint64, uint64Pair]
	// BeneficiaryChangeWindow is the waiting period and the life of a proposal
	// in seconds; unset means the presets.
	BeneficiaryChangeWindow collections.Item[uint64Pair]
}

func newVestingStore(sb *collections.SchemaBuilder, cdc codec.Codec) VestingStore {
	pairValue := collcodec.KeyToValueCodec(collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key))
	return VestingStore{
		VestingGrants: collections.NewMap(sb, types.VestingGrantsPrefix, "vesting_grants", collections.Uint64Key, codec.CollValue[types.VestingGrant](cdc)),
		VestingByBeneficiary: collections.NewKeySet(sb, vestingByBeneficiaryPrefix, "vesting_by_beneficiary",
			collections.PairKeyCodec(collections.BytesKey, collections.Uint64Key)),
		BeneficiaryChanges:      collections.NewMap(sb, beneficiaryChangesPrefix, "beneficiary_changes", collections.Uint64Key, pairValue),
		BeneficiaryChangeWindow: collections.NewItem(sb, beneficiaryChangeWindowKey, "beneficiary_change_window", pairValue),
	}
}

// vestingBank is the part of the bank the genesis check reads. It is asked for
// here because types.BankKeeper does not carry it.
type vestingBank interface {
	GetBalance(ctx context.Context, addr sdk.AccAddress, denom string) sdk.Coin
	BlockedAddr(addr sdk.AccAddress) bool
}

// importVesting writes the grants and refuses a vesting account that does not
// hold exactly what they still have to pay.
func (k Keeper) importVesting(ctx context.Context, gs types.GenesisState) error {
	outstanding, err := types.VestingOutstanding(gs.VestingGrants)
	if err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "vesting_grants", k.VestingGrants, gs.VestingGrants,
		func(v types.VestingGrant) uint64 { return v.Id }); err != nil {
		return err
	}
	bank, ok := k.bankKeeper.(vestingBank)
	if !ok {
		if len(gs.VestingGrants) == 0 {
			return nil
		}
		return fmt.Errorf("vesting_grants cannot be checked: the bank keeper of x/emission reports no balances")
	}
	for i, grant := range gs.VestingGrants {
		if err := grant.Validate(); err != nil {
			return fmt.Errorf("vesting_grants[%d]: %w", i, err)
		}
		beneficiary, err := k.addressCodec.StringToBytes(grant.BeneficiaryAddress)
		if err != nil {
			return fmt.Errorf("vesting_grants[%d]: beneficiary_address: %w", i, err)
		}
		// Such an account can neither be paid nor sign a change of address.
		if bank.BlockedAddr(beneficiary) {
			return fmt.Errorf("vesting_grants[%d]: beneficiary_address cannot receive coins", i)
		}
		if err := k.VestingByBeneficiary.Set(ctx, collections.Join(beneficiary, grant.Id)); err != nil {
			return err
		}
	}
	balance := bank.GetBalance(ctx, k.authKeeper.GetModuleAddress(types.VestingModuleName), types.NativeDenom).Amount
	if !balance.IsUint64() || balance.Uint64() != outstanding {
		return fmt.Errorf("the %s account holds %s %s, but the grants have %d left to pay",
			types.VestingModuleName, balance, types.NativeDenom, outstanding)
	}
	return nil
}

// exportVesting leaves out the proposed changes of beneficiary: genesis cannot
// carry their times, and without those an import would revive an expired one.
// The beneficiary proposes again on the new chain.
func (s VestingStore) exportVesting(ctx context.Context, gs *types.GenesisState) (err error) {
	gs.VestingGrants, err = modulekit.ExportRows(ctx, "vesting_grants", s.VestingGrants)
	for i := range gs.VestingGrants {
		gs.VestingGrants[i].PendingBeneficiaryAddress = ""
	}
	return err
}
