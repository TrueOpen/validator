package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/emission/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
)

// VestingStore holds the locked genesis allocations by grant id.
type VestingStore struct {
	VestingGrants collections.Map[uint64, types.VestingGrant]
}

func newVestingStore(sb *collections.SchemaBuilder, cdc codec.Codec) VestingStore {
	return VestingStore{
		VestingGrants: collections.NewMap(sb, types.VestingGrantsPrefix, "vesting_grants", collections.Uint64Key, codec.CollValue[types.VestingGrant](cdc)),
	}
}

func (s VestingStore) importVesting(ctx context.Context, gs types.GenesisState) error {
	return modulekit.ImportRows(ctx, "vesting_grants", s.VestingGrants, gs.VestingGrants,
		func(v types.VestingGrant) uint64 { return v.Id })
}

func (s VestingStore) exportVesting(ctx context.Context, gs *types.GenesisState) (err error) {
	gs.VestingGrants, err = modulekit.ExportRows(ctx, "vesting_grants", s.VestingGrants)
	return err
}

// ClaimVestedFor releases what beneficiary may take from the grant.
func (k Keeper) ClaimVestedFor(context.Context, sdk.AccAddress, uint64) (uint64, error) {
	return 0, types.ErrNotImplemented
}

// ProposeBeneficiaryFor is the first step of moving a grant to next.
func (k Keeper) ProposeBeneficiaryFor(context.Context, sdk.AccAddress, uint64, sdk.AccAddress) error {
	return types.ErrNotImplemented
}

// AcceptBeneficiaryFor is the second step, taken by next.
func (k Keeper) AcceptBeneficiaryFor(context.Context, sdk.AccAddress, uint64) error {
	return types.ErrNotImplemented
}
