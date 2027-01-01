package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"cosmossdk.io/core/store"
	sdkmath "cosmossdk.io/math"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/issuance/types"
	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// Dependencies are the other keepers issuance calls.
type Dependencies struct {
	Bank types.BankKeeper
	Hub  types.HubKeeper
}

type (
	// addressKey is a burner and the sequence of a burn.
	addressKey = collections.Pair[string, uint64]
	// dayKey is a UTC day and the sequence of a burn.
	dayKey = collections.Pair[uint64, uint64]
	// withdrawalKey is a burner and its withdrawal_reference.
	withdrawalKey = collections.Pair[string, string]
)

// Keeper creates and destroys the business denom and keeps the books of it. It decides
// what may be created, not who may ask: x/custody calls it for the members of the
// issuer's account, and nothing else does.
type Keeper struct {
	deps Dependencies

	Schema     collections.Schema
	Params     collections.Item[types.IssuanceParamsV1]
	ParamsMeta collections.Item[types.IssuanceParamsMetaState]
	Pause      collections.Item[types.IssuancePauseState]
	Totals     collections.Item[types.IssuanceTotals]
	DayUsage   collections.Item[types.IssuanceDayUsage]
	Mints      collections.Map[uint64, types.MintRecord]
	Burns      collections.Map[uint64, types.BurnRecord]

	// Derived from the records and rebuilt by InitGenesis. MintByDeposit has the
	// DepositKey of a reference.
	MintByDeposit    collections.Map[string, uint64]
	BurnsByAddress   collections.KeySet[addressKey]
	BurnsByDay       collections.KeySet[dayKey]
	BurnByWithdrawal collections.Map[withdrawalKey, uint64]
}

func NewKeeper(storeService store.KVStoreService, cdc codec.Codec, addressCodec address.Codec, deps Dependencies) Keeper {
	sb := collections.NewSchemaBuilder(storeService)
	addressKeys := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	k := Keeper{
		deps: deps,

		Params:     collections.NewItem(sb, types.ParamsKey, "params", codec.CollValue[types.IssuanceParamsV1](cdc)),
		ParamsMeta: collections.NewItem(sb, types.ParamsMetaKey, "params_meta", codec.CollValue[types.IssuanceParamsMetaState](cdc)),
		Pause:      collections.NewItem(sb, types.PauseKey, "pause", codec.CollValue[types.IssuancePauseState](cdc)),
		Totals:     collections.NewItem(sb, types.TotalsKey, "totals", codec.CollValue[types.IssuanceTotals](cdc)),
		DayUsage:   collections.NewItem(sb, types.DayUsageKey, "day_usage", codec.CollValue[types.IssuanceDayUsage](cdc)),
		Mints:      collections.NewMap(sb, types.MintsPrefix, "mints", collections.Uint64Key, codec.CollValue[types.MintRecord](cdc)),
		Burns:      collections.NewMap(sb, types.BurnsPrefix, "burns", collections.Uint64Key, codec.CollValue[types.BurnRecord](cdc)),

		MintByDeposit: collections.NewMap(sb, types.MintByDepositPrefix, "mint_by_deposit", collections.StringKey, collections.Uint64Value),
		BurnsByAddress: collections.NewKeySet(sb, types.BurnsByAddressPrefix, "burns_by_address",
			collections.PairKeyCodec(addressKeys, collections.Uint64Key)),
		BurnsByDay: collections.NewKeySet(sb, types.BurnsByDayPrefix, "burns_by_day",
			collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key)),
		BurnByWithdrawal: collections.NewMap(sb, types.BurnByWithdrawalPrefix, "burn_by_withdrawal",
			collections.PairKeyCodec(addressKeys, collections.StringKey), collections.Uint64Value),
	}
	schema, err := sb.Build()
	if err != nil {
		panic(err)
	}
	k.Schema = schema
	return k
}

func (k Keeper) denom(ctx context.Context) string {
	return k.deps.Hub.GetHubParams(sdk.UnwrapSDKContext(ctx)).BusinessDenom
}

func (k Keeper) coins(ctx context.Context, amount uint64) sdk.Coins {
	return sdk.NewCoins(sdk.NewCoin(k.denom(ctx), sdkmath.NewIntFromUint64(amount)))
}

// InitGenesis runs after x/bank and x/hub. A chain that starts, and one that gets the
// module by an upgrade, has no records: what exists then is the opening supply.
func (k Keeper) InitGenesis(ctx context.Context, gs types.GenesisState) error {
	if err := gs.Validate(); err != nil {
		return err
	}
	if len(gs.Mints)+len(gs.Burns) == 0 && gs.Totals.OpeningSupply == shared.NewAmount(0) {
		supply := k.deps.Bank.GetSupply(ctx, k.denom(ctx)).Amount
		if !supply.IsUint64() {
			return types.ErrOverflow.Wrapf("the supply is %s", supply)
		}
		gs.Totals.OpeningSupply = shared.NewAmount(supply.Uint64())
	}
	if err := k.Params.Set(ctx, gs.Params); err != nil {
		return err
	}
	if err := k.ParamsMeta.Set(ctx, gs.ParamsMeta); err != nil {
		return err
	}
	if err := k.Pause.Set(ctx, gs.Pause); err != nil {
		return err
	}
	if err := k.Totals.Set(ctx, gs.Totals); err != nil {
		return err
	}
	if err := k.DayUsage.Set(ctx, gs.DayUsage); err != nil {
		return err
	}
	for _, mint := range gs.Mints {
		if err := k.storeMint(ctx, mint); err != nil {
			return err
		}
	}
	for _, burn := range gs.Burns {
		if err := k.storeBurn(ctx, burn); err != nil {
			return err
		}
	}
	return k.CheckSupply(ctx)
}

func (k Keeper) ExportGenesis(ctx context.Context) (*types.GenesisState, error) {
	gs := &types.GenesisState{}
	var err error
	if gs.Params, err = k.Params.Get(ctx); err != nil {
		return nil, err
	}
	if gs.ParamsMeta, err = k.ParamsMeta.Get(ctx); err != nil {
		return nil, err
	}
	if gs.Pause, err = k.Pause.Get(ctx); err != nil {
		return nil, err
	}
	if gs.Totals, err = k.Totals.Get(ctx); err != nil {
		return nil, err
	}
	if gs.DayUsage, err = k.DayUsage.Get(ctx); err != nil {
		return nil, err
	}
	if gs.Mints, err = modulekit.ExportRows(ctx, "mints", k.Mints); err != nil {
		return nil, err
	}
	gs.Burns, err = modulekit.ExportRows(ctx, "burns", k.Burns)
	return gs, err
}

// CheckSupply is the invariant of the module: the supply is what was there at the
// start, plus what the records created, minus what they destroyed. It reads a fixed
// number of rows. With a bridge the equation is the one of x/hub.
func (k Keeper) CheckSupply(ctx context.Context) error {
	if bridged, err := k.deps.Hub.HasBridgeRoute(ctx); err != nil || bridged {
		return err
	}
	totals, err := k.Totals.Get(ctx)
	if err != nil {
		return err
	}
	expected, err := expectedSupply(totals)
	if err != nil {
		return err
	}
	if supply := k.deps.Bank.GetSupply(ctx, k.denom(ctx)); !supply.Amount.Equal(expected) {
		return types.ErrSupply.Wrapf("it is %s, the records say %s", supply, expected)
	}
	return nil
}

func expectedSupply(totals types.IssuanceTotals) (sdkmath.Int, error) {
	sum := sdkmath.ZeroInt()
	for _, amount := range []shared.Amount{totals.OpeningSupply, totals.Minted, totals.Reminted} {
		value, err := shared.ParseAmount(amount)
		if err != nil {
			return sum, err
		}
		sum = sum.Add(sdkmath.NewIntFromUint64(value))
	}
	burned, err := shared.ParseAmount(totals.Burned)
	return sum.Sub(sdkmath.NewIntFromUint64(burned)), err
}

// InvariantSupply names the check of CheckSupply.
const InvariantSupply = "supply"

// Invariant is one check the application runs.
type Invariant struct {
	Name  string
	Check func(context.Context) error
}

// InvariantChecks are the invariants of the module.
func (k Keeper) InvariantChecks() []Invariant {
	return []Invariant{{Name: InvariantSupply, Check: k.CheckSupply}}
}

// now is the block time in UNIX seconds.
func now(ctx context.Context) (uint64, error) {
	seconds := sdk.UnwrapSDKContext(ctx).BlockTime().Unix()
	if seconds < 0 {
		return 0, types.ErrBlockTime
	}
	return uint64(seconds), nil
}

// today is what was created on the current UTC day.
func (k Keeper) today(ctx context.Context) (types.IssuanceDayUsage, error) {
	seconds, err := now(ctx)
	if err != nil {
		return types.IssuanceDayUsage{}, err
	}
	usage, err := k.DayUsage.Get(ctx)
	if err != nil {
		return usage, err
	}
	if day := seconds / types.SecondsPerDay; usage.Day != day {
		usage = types.IssuanceDayUsage{Day: day, Amount: shared.NewAmount(0)}
	}
	return usage, nil
}

func (k Keeper) burn(ctx context.Context, sequence uint64) (types.BurnRecord, error) {
	burn, err := k.Burns.Get(ctx, sequence)
	if errors.Is(err, collections.ErrNotFound) {
		return burn, types.ErrNotFound.Wrapf("burn %d", sequence)
	}
	return burn, err
}

func (k Keeper) storeMint(ctx context.Context, mint types.MintRecord) error {
	if err := k.Mints.Set(ctx, mint.Sequence, mint); err != nil {
		return err
	}
	return k.MintByDeposit.Set(ctx, types.DepositKey(mint.DepositReference), mint.Sequence)
}

func (k Keeper) storeBurn(ctx context.Context, burn types.BurnRecord) error {
	if err := k.Burns.Set(ctx, burn.Sequence, burn); err != nil {
		return err
	}
	if err := k.BurnsByAddress.Set(ctx, collections.Join(burn.BurnerAddress, burn.Sequence)); err != nil {
		return err
	}
	if err := k.BurnsByDay.Set(ctx, collections.Join(burn.Time/types.SecondsPerDay, burn.Sequence)); err != nil {
		return err
	}
	if err := k.BurnByWithdrawal.Set(ctx, collections.Join(burn.BurnerAddress, burn.WithdrawalReference), burn.Sequence); err != nil {
		return fmt.Errorf("burn %d: %w", burn.Sequence, err)
	}
	return nil
}
