package app

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	genutiltypes "github.com/cosmos/cosmos-sdk/x/genutil/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

const (
	seatGateway   = stakebooktypes.StakeRole_STAKE_ROLE_GATEWAY
	seatValidator = stakebooktypes.StakeRole_STAKE_ROLE_VALIDATOR
)

func seatAddress(role stakebooktypes.StakeRole, n int) string {
	return sdk.AccAddress(bytes.Repeat([]byte{byte(role)*40 + byte(n)}, 20)).String()
}

// seatRows writes the seats of the first gateways and validators of a chain that
// starts on day, and takes them out of what the pool has available.
func seatRows(gs *stakebooktypes.GenesisState, day uint64, gateways, validators int) {
	amount, none := shared.NewAmount(mainnetSeatAmount), shared.NewAmount(0)
	for _, part := range []struct {
		role  stakebooktypes.StakeRole
		count int
	}{{seatGateway, gateways}, {seatValidator, validators}} {
		for n := range part.count {
			address := seatAddress(part.role, n)
			gs.BootstrapSlots = append(gs.BootstrapSlots, stakebooktypes.BootstrapSlot{
				Address: address, Role: part.role, Amount: amount, ExpiryDay: day + mainnetMaxSeatDays, AllocationId: uint64(len(gs.BootstrapSlots) + 1),
			})
			gs.OperatorFloors = append(gs.OperatorFloors, stakebooktypes.OperatorFloor{Address: address, Role: part.role, Amount: amount})
			if part.role == seatGateway {
				gs.GatewayStakes = append(gs.GatewayStakes, stakebooktypes.GatewayStake{GatewayAddress: address, Real: none, Bootstrap: amount})
			} else {
				gs.ValidatorStakes = append(gs.ValidatorStakes, stakebooktypes.ValidatorStake{
					ValidatorAddress: address, SelfReal: none, SelfBootstrap: amount, DelegatedTotal: none, TotalShares: "0", CommissionBps: 500,
				})
			}
		}
		if part.count != 0 {
			gs.BootstrapPool.RoleUsage = append(gs.BootstrapPool.RoleUsage, stakebooktypes.BootstrapRoleUsage{
				Role: part.role, Allocated: shared.NewAmount(uint64(part.count) * mainnetSeatAmount), Frozen: none,
			})
		}
	}
	slices.SortFunc(gs.BootstrapPool.RoleUsage, func(a, b stakebooktypes.BootstrapRoleUsage) int { return int(a.Role) - int(b.Role) })
	gs.NextAllocationId = uint64(len(gs.BootstrapSlots) + 1)
	gs.BootstrapPool.Allocated = shared.NewAmount(uint64(gateways+validators) * mainnetSeatAmount)
}

func TestMainnetGenesisMayListTheFirstSeats(t *testing.T) {
	app := newTestApp(t)
	cdc := app.appCodec
	const day = uint64(20_700)
	check := func(gateways, validators int, change func(*mainnetGenesis), sections func(map[string]json.RawMessage)) error {
		g := newMainnetGenesis()
		g.emission.Bucket.GenesisDay, g.emission.Bucket.Day = day, day-1
		seatRows(g.stakebook, day, gateways, validators)
		g.stakebook.BootstrapPool.Available = shared.NewAmount(300_000_000*1_000_000 - uint64(gateways+validators)*mainnetSeatAmount)
		for n := range gateways {
			service := sdk.AccAddress(bytes.Repeat([]byte{8}, 20)).String()
			g.hub.Builders = append(g.hub.Builders, hubtypes.BuilderState{BuilderAddress: seatAddress(seatGateway, n), CurrentServiceAddress: service})
		}
		change(&g)
		modules := g.sections(cdc)
		var staking stakingtypes.GenesisState
		var genutil genutiltypes.GenesisState
		for n := range validators {
			operator := sdk.ValAddress(sdk.MustAccAddressFromBech32(seatAddress(seatValidator, n))).String()
			if n == 0 {
				staking.Validators = append(staking.Validators, stakingtypes.Validator{
					OperatorAddress: operator, Tokens: sdkmath.OneInt(), DelegatorShares: sdkmath.LegacyOneDec(), MinSelfDelegation: sdkmath.OneInt(),
					Commission: stakingtypes.NewCommission(sdkmath.LegacyZeroDec(), sdkmath.LegacyZeroDec(), sdkmath.LegacyZeroDec()),
				})
				continue
			}
			create, err := stakingtypes.NewMsgCreateValidator(operator, ed25519.GenPrivKey().PubKey(), sdk.NewInt64Coin("stake", 1),
				stakingtypes.Description{Moniker: "v"}, stakingtypes.NewCommissionRates(sdkmath.LegacyZeroDec(), sdkmath.LegacyZeroDec(), sdkmath.LegacyZeroDec()), sdkmath.OneInt())
			require.NoError(t, err)
			builder := app.txConfig.NewTxBuilder()
			require.NoError(t, builder.SetMsgs(create))
			raw, err := app.txConfig.TxJSONEncoder()(builder.GetTx())
			require.NoError(t, err)
			genutil.GenTxs = append(genutil.GenTxs, raw)
		}
		staking.Params = stakingtypes.DefaultParams()
		modules[stakingtypes.ModuleName], modules[genutiltypes.ModuleName] = cdc.MustMarshalJSON(&staking), cdc.MustMarshalJSON(&genutil)
		if sections != nil {
			sections(modules)
		}
		raw, err := json.Marshal(modules)
		require.NoError(t, err)
		return CheckMainnetGenesis(cdc, "trueopen-1", 1, raw)
	}
	same := func(*mainnetGenesis) {}
	require.NoError(t, check(0, 0, same, nil), "nothing lent")
	require.NoError(t, check(3, 4, same, nil), "all seven seats")
	require.NoError(t, check(3, 0, same, nil), "fewer seats")

	slot := func(g *mainnetGenesis, i int) *stakebooktypes.BootstrapSlot { return &g.stakebook.BootstrapSlots[i] }
	for want, change := range map[string]func(*mainnetGenesis){
		"nothing frozen":            func(g *mainnetGenesis) { g.stakebook.BootstrapPool.Frozen = shared.NewAmount(1) },
		"nobody may be blacklisted": func(g *mainnetGenesis) { g.stakebook.Blacklist = make([]stakebooktypes.BlacklistEntry, 1) },
		"lent nothing on a day":     func(g *mainnetGenesis) { g.stakebook.BootstrapPool.AllocationDay = day },
		"the sum of the seats": func(g *mainnetGenesis) {
			g.stakebook.BootstrapPool.Allocated = shared.NewAmount(7*mainnetSeatAmount - 1)
		},
		"needs its genesis_day":                         func(g *mainnetGenesis) { g.emission.Bucket.GenesisDay = 0 },
		"only a gateway or a validator may have a seat": func(g *mainnetGenesis) { slot(g, 0).Role = stakebooktypes.StakeRole_STAKE_ROLE_GPU },
		"a seat has exactly 30000000000000uto1":         func(g *mainnetGenesis) { slot(g, 6).Amount = shared.NewAmount(mainnetSeatAmount + 1) },
		"has a seat already":                            func(g *mainnetGenesis) { slot(g, 1).Address = slot(g, 0).Address },
		"is not registered as STAKE_ROLE_GATEWAY":       func(g *mainnetGenesis) { g.hub.Builders = g.hub.Builders[:2] },
		"is not registered as STAKE_ROLE_VALIDATOR":     func(g *mainnetGenesis) { slot(g, 6).Address = seatAddress(seatValidator, 9) },
		"must be within 180 days after genesis_day":     func(g *mainnetGenesis) { slot(g, 2).ExpiryDay++ },
		"got 20700":                   func(g *mainnetGenesis) { slot(g, 2).ExpiryDay = day },
		"operator_floors needs a row": func(g *mainnetGenesis) { g.stakebook.OperatorFloors = g.stakebook.OperatorFloors[1:] },
		"has no row of STAKE_ROLE_VALIDATOR": func(g *mainnetGenesis) {
			caps := g.stakebook.Params.BootstrapRoleCaps
			g.stakebook.Params.BootstrapRoleCaps = []stakebooktypes.RoleCap{caps[0], caps[2], caps[3]}
		},
		"must hold 1260000000000000uto1": func(g *mainnetGenesis) { g.stakebook.BootstrapPool.Available = shared.NewAmount(0) },
	} {
		require.ErrorContains(t, check(3, 4, change, nil), want)
	}
	require.ErrorContains(t, check(4, 4, same, nil), "at most 7 seats, got 8")
	require.ErrorContains(t, check(4, 3, same, nil), "the seats of STAKE_ROLE_GATEWAY take 120000000000000 of at most 90000000000000")
	require.ErrorContains(t, check(0, 0, func(g *mainnetGenesis) {
		g.stakebook.BootstrapPool.Allocated = shared.NewAmount(1)
	}, nil), "lists no seat")
	require.ErrorContains(t, check(0, 2, same, func(modules map[string]json.RawMessage) { delete(modules, genutiltypes.ModuleName) }), "is not registered as STAKE_ROLE_VALIDATOR")
}

// A gateway with a seat of the genesis file may dispatch from the first block, and
// the pool takes the seat back on its last day.
func TestGenesisSeatsServeFromTheFirstBlock(t *testing.T) {
	app := newTestApp(t)
	state, valHash := nativeTokenGenesis(t, app)
	cdc := app.AppCodec()
	const start = uint64(20_600)
	var gs stakebooktypes.GenesisState
	cdc.MustUnmarshalJSON(state[stakebooktypes.ModuleName], &gs)
	seatRows(&gs, start, 3, 4)
	state[stakebooktypes.ModuleName] = cdc.MustMarshalJSON(&gs)

	var bank banktypes.GenesisState
	cdc.MustUnmarshalJSON(state[banktypes.ModuleName], &bank)
	moved := sdk.NewCoins(sdk.NewCoin(shared.NativeDenom, sdkmath.NewIntFromUint64(7*mainnetSeatAmount)))
	paid := false
	for i := range bank.Balances {
		if !paid && bank.Balances[i].Coins.IsAllGTE(moved) {
			bank.Balances[i].Coins, paid = bank.Balances[i].Coins.Sub(moved...), true
		}
	}
	require.True(t, paid)
	bank.Balances = append(bank.Balances, banktypes.Balance{Address: authtypes.NewModuleAddress(stakebooktypes.BootstrapPoolModuleName).String(), Coins: moved})
	state[banktypes.ModuleName] = cdc.MustMarshalJSON(&bank)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)

	k := app.StakebookKeeper
	at := func(day uint64) sdk.Context {
		return app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: 2, Time: time.Unix(int64(day*86_400), 0)})
	}
	require.NoError(t, k.EnsureBootstrapInvariant(at(start)))
	for n := range 3 {
		gateway := sdk.MustAccAddressFromBech32(seatAddress(seatGateway, n))
		allowed, err := k.GatewayMayDispatch(at(start), gateway)
		require.NoError(t, err)
		require.True(t, allowed)
		allowed, err = k.GatewayMayDispatch(at(start+mainnetMaxSeatDays), gateway)
		require.NoError(t, err)
		require.False(t, allowed, "a seat that has ended counts for nothing")
	}
	ctx := at(start + mainnetMaxSeatDays)
	require.NoError(t, k.EndBlocker(ctx))
	pool, err := k.BootstrapPool.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(0), pool.Allocated)
	require.Equal(t, shared.NewAmount(7*mainnetSeatAmount), pool.Available)
	require.NoError(t, k.EnsureBootstrapInvariant(ctx))
}
