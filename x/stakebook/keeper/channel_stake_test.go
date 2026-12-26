package keeper

import (
	"math"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

func TestChannelStakeLifecycle(t *testing.T) {
	f := newFixture(t)
	owner := f.account(1, 3_000)

	response, err := f.deposit(owner, "", 1_500)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(1_500), response.Real)
	require.Equal(t, uint64(1_500), f.balance(owner))
	require.Equal(t, shared.NewAmount(100), f.slot(owner).Quota)

	started := testDay*secondsPerDay + 100
	first, err := f.unbond(owner, 600)
	require.NoError(t, err)
	require.Equal(t, uint64(1), first.UnbondingId)
	require.Equal(t, started+14*secondsPerDay, first.MatureTime)
	require.Equal(t, shared.NewAmount(60), f.slot(owner).Quota, "unbonding stake gives no quota at once")

	f.at(testDay+1, 0)
	second, err := f.unbond(owner, 900)
	require.NoError(t, err)
	require.Equal(t, uint64(2), second.UnbondingId)
	_, err = f.unbond(owner, 1)
	require.ErrorIs(t, err, types.ErrInsufficientStake)
	require.Equal(t, types.QueueTier_QUEUE_TIER_P3, f.slot(owner).QueueTier)

	// A new deposit and a shorter period leave the running entries alone.
	_, err = f.deposit(owner, "", 300)
	require.NoError(t, err)
	params, err := f.k.Params.Get(f.ctx)
	require.NoError(t, err)
	params.ChannelUnbondDays = 1
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	require.Equal(t, first.MatureTime, f.slot(owner).Stake.Unbonding[0].MatureTime)

	f.at(testDay+14, 99)
	early := f.withdraw(owner)
	require.Equal(t, noop, early.Status)
	require.Equal(t, shared.NewAmount(0), early.Amount)

	f.at(testDay+14, 100)
	paid := f.withdraw(owner)
	require.Equal(t, uint32(1), paid.Entries)
	require.Equal(t, shared.NewAmount(600), paid.Amount)
	require.Equal(t, uint64(1_800), f.balance(owner))
	require.Equal(t, noop, f.withdraw(owner).Status)

	f.at(testDay+15, 0)
	_, err = f.unbond(owner, 300)
	require.NoError(t, err)
	f.requireRoundTrip()
	f.at(testDay+16, 0)
	paid = f.withdraw(owner)
	require.Equal(t, uint32(2), paid.Entries)
	require.Equal(t, uint64(3_000), f.balance(owner))
	require.Zero(t, f.host.balances[string(moduleAddress(types.ModuleName))])
	found, err := f.k.ChannelStakes.Has(f.ctx, owner)
	require.NoError(t, err)
	require.False(t, found, "an empty row is removed")
}

func TestDepositBeneficiary(t *testing.T) {
	f := newFixture(t)
	payer, holder := f.account(1, 1_000), f.account(2, 0)
	_, err := f.deposit(payer, holder, 1_000)
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(1_000), f.slot(holder).Stake.Real)
	require.Equal(t, shared.NewAmount(0), f.slot(payer).Stake.Real)
	_, err = f.unbond(payer, 1)
	require.ErrorIs(t, err, types.ErrInsufficientStake, "the stake belongs to the beneficiary")

	_, err = f.unbond(holder, 1_000)
	require.NoError(t, err)
	f.at(testDay+14, 100)
	require.Equal(t, shared.NewAmount(0), f.withdraw(payer).Amount)
	f.withdraw(holder)
	require.Equal(t, uint64(1_000), f.balance(holder))

	module, err := f.k.stakeAccount()
	require.NoError(t, err)
	_, err = f.deposit(holder, module, 1)
	require.ErrorIs(t, err, types.ErrInvalidAddress, "nobody could ever unbond it")
	require.Equal(t, uint64(1_000), f.balance(holder))
}

// TestCustodyAccountsCannotDeposit covers both addresses of a deposit. A custody
// account has no unbonding action.
func TestCustodyAccountsCannotDeposit(t *testing.T) {
	f := newFixture(t)
	owner, custody := f.account(1, 1_000), f.account(2, 1_000)
	raw, err := f.k.addressCodec.StringToBytes(custody)
	require.NoError(t, err)
	f.host.custody[string(raw)] = true
	before := f.store()

	_, err = f.deposit(owner, custody, 100)
	require.ErrorIs(t, err, types.ErrInvalidAddress)
	require.ErrorContains(t, err, "beneficiary_address")
	for _, role := range []types.StakeRole{
		channel, types.StakeRole_STAKE_ROLE_GPU, types.StakeRole_STAKE_ROLE_GATEWAY, types.StakeRole_STAKE_ROLE_VALIDATOR,
	} {
		_, err = f.msgs.DepositRealStake(f.ctx, &types.MsgDepositRealStake{DepositorAddress: custody, Role: role, Amount: shared.NewAmount(100)})
		require.ErrorIs(t, err, types.ErrInvalidAddress, role)
		require.ErrorContains(t, err, "depositor_address")
	}
	_, err = f.deposit(custody, owner, 100)
	require.ErrorIs(t, err, types.ErrInvalidAddress)

	f.k.SetVotingReaders(nil, nil)
	_, err = f.deposit(owner, "", 100)
	require.ErrorIs(t, err, types.ErrNotImplemented, "an app that did not connect custody refuses deposits")
	require.Equal(t, before, f.store())
	require.Equal(t, uint64(1_000), f.balance(owner))
	require.Equal(t, uint64(1_000), f.balance(custody))

	f.k.SetVotingReaders(f.host, f.host)
	_, err = f.deposit(owner, "", 100)
	require.NoError(t, err)
}

func TestStakeMessageRefusals(t *testing.T) {
	f := newFixture(t)
	owner := f.account(1, 100)
	before := f.store()
	deposit := func(role types.StakeRole, amount, beneficiary string) error {
		_, err := f.msgs.DepositRealStake(f.ctx, &types.MsgDepositRealStake{
			DepositorAddress: owner, Role: role, Amount: shared.Amount{AtomicUnits: amount}, BeneficiaryAddress: beneficiary,
		})
		return err
	}
	unbond := func(role types.StakeRole, amount string) error {
		_, err := f.msgs.RequestUnbond(f.ctx, &types.MsgRequestUnbond{OwnerAddress: owner, Role: role, Amount: shared.Amount{AtomicUnits: amount}})
		return err
	}
	for _, amount := range []string{"", "0", "01", "-1", "18446744073709551616"} {
		require.ErrorIs(t, deposit(channel, amount, ""), types.ErrInvalidStakeAmount, amount)
		require.ErrorIs(t, unbond(channel, amount), types.ErrInvalidStakeAmount, amount)
	}
	for _, role := range []types.StakeRole{types.StakeRole_STAKE_ROLE_UNSPECIFIED, 9} {
		require.ErrorIs(t, deposit(role, "1", ""), types.ErrInvalidStakeRole)
		require.ErrorIs(t, unbond(role, "1"), types.ErrInvalidStakeRole)
	}
	for _, role := range []types.StakeRole{types.StakeRole_STAKE_ROLE_VALIDATOR, types.StakeRole_STAKE_ROLE_GATEWAY} {
		require.ErrorIs(t, deposit(role, "1", ""), types.ErrNotImplemented)
		require.ErrorIs(t, unbond(role, "1"), types.ErrNotImplemented)
		require.ErrorIs(t, deposit(role, "1", owner), types.ErrInvalidStakeRole)
	}
	require.ErrorIs(t, deposit(types.StakeRole_STAKE_ROLE_GPU, "1", ""), types.ErrNotImplemented)
	require.ErrorIs(t, unbond(types.StakeRole_STAKE_ROLE_GPU, "1"), types.ErrInvalidStakeRole)
	require.ErrorIs(t, deposit(channel, "1", "bad"), types.ErrInvalidAddress)
	require.ErrorContains(t, deposit(channel, "101", ""), "insufficient funds")
	_, err := f.msgs.WithdrawUnbonded(f.ctx, &types.MsgWithdrawUnbonded{OwnerAddress: "bad"})
	require.ErrorIs(t, err, types.ErrInvalidAddress)
	require.Equal(t, before, f.store())
	require.Equal(t, uint64(100), f.balance(owner))
}

func TestUnbondingEntriesAreBounded(t *testing.T) {
	f := newFixture(t)
	owner := f.account(1, 1_000)
	_, err := f.deposit(owner, "", 1_000)
	require.NoError(t, err)
	for i := 0; i < maxChannelUnbondings; i++ {
		_, err := f.unbond(owner, 1)
		require.NoError(t, err)
	}
	_, err = f.unbond(owner, 1)
	require.ErrorIs(t, err, types.ErrTooManyUnbondings)
	f.at(testDay+14, 100)
	require.Equal(t, uint32(maxChannelUnbondings), f.withdraw(owner).Entries)
	_, err = f.unbond(owner, 900)
	require.NoError(t, err)
}

// TestDepositsAddUp guards the overflow checks from both sides: ordinary sums
// pass, up to the largest one that fits.
func TestDepositsAddUp(t *testing.T) {
	f := newFixture(t)
	owner := f.account(1, math.MaxUint64)
	for _, step := range []struct{ amount, want uint64 }{{1, 1}, {2, 3}, {math.MaxUint64 - 3, math.MaxUint64}} {
		response, err := f.deposit(owner, "", step.amount)
		require.NoError(t, err)
		require.Equal(t, shared.NewAmount(step.want), response.Real)
	}
	for _, amount := range []uint64{1, 2} {
		_, err := f.unbond(owner, amount)
		require.NoError(t, err)
	}
	f.at(testDay+14, 100)
	require.Equal(t, shared.NewAmount(3), f.withdraw(owner).Amount)
}

func TestStakeOverflowIsRefused(t *testing.T) {
	f := newFixture(t)
	owner := f.account(1, math.MaxUint64)
	_, err := f.deposit(owner, "", math.MaxUint64)
	require.NoError(t, err)
	f.account(1, 1)
	_, err = f.deposit(owner, "", 1)
	require.ErrorIs(t, err, types.ErrInvalidStakeAmount)
	require.NoError(t, f.k.NextUnbondingID.Set(f.ctx, math.MaxUint64))
	_, err = f.unbond(owner, 1)
	require.ErrorContains(t, err, "used up")
}

func TestBootstrapStakeGivesQuotaButNoTier(t *testing.T) {
	f := newFixture(t)
	owner, payer := f.account(1, 1_500), f.account(2, 0)
	require.NoError(t, f.k.setChannelBootstrap(f.ctx, owner, 1_500))
	slot := f.slot(owner)
	require.Equal(t, shared.NewAmount(100), slot.Quota)
	require.Equal(t, types.QueueTier_QUEUE_TIER_P2, slot.QueueTier)
	_, err := f.unbond(owner, 1)
	require.ErrorIs(t, err, types.ErrInsufficientStake, "bootstrap funds never leave")
	_, err = f.deposit(owner, "", 100)
	require.ErrorIs(t, err, types.ErrNotImplemented, "the replacement belongs to the bootstrap rules")
	require.Equal(t, uint64(1_500), f.balance(owner))

	f.bind(owner, payer)
	_, reserved := f.reserve(payer, testDay, 80)
	require.Equal(t, uint64(80), reserved)
	require.NoError(t, f.k.setChannelBootstrap(f.ctx, owner, 0))
	_, reserved = f.reserve(payer, testDay, 80)
	require.Zero(t, reserved)
	used, held, highest := f.usage(owner, testDay)
	require.Equal(t, []uint64{0, 80, 100}, []uint64{used, held, highest})
	f.requireRoundTrip()
}

// TestVotingPowerFollowsRealStake checks the snapshots after each kind of
// change. Bootstrap funds and unbonding amounts give no voting power.
func TestVotingPowerFollowsRealStake(t *testing.T) {
	f := newFixture(t)
	owner, other := f.account(1, 10_000), f.account(2, 10_000)
	must := func(err error) {
		t.Helper()
		require.NoError(t, err)
		f.requireVotingPower()
	}
	_, err := f.deposit(owner, "", 1_500)
	must(err)
	_, err = f.deposit(other, owner, 700)
	must(err)
	must(f.k.setChannelBootstrap(f.ctx, owner, 900))
	must(f.k.setChannelBootstrap(f.ctx, owner, 0))
	must(f.k.setChannelBootstrap(f.ctx, other, 900))
	_, err = f.unbond(owner, 200)
	must(err)
	_, err = f.unbond(owner, 2_000)
	must(err)
	f.at(testDay+15, 0)
	require.Equal(t, shared.NewAmount(2_200), f.withdraw(owner).Amount)
	must(nil)
	_, err = f.deposit(owner, "", 1)
	must(err)
}

func TestQueueTierReadsRealStakeOnly(t *testing.T) {
	params := types.DefaultParams()
	const to1 = 1_000_000
	for _, tc := range []struct {
		real, bootstrap uint64
		want            types.QueueTier
	}{
		{0, 0, types.QueueTier_QUEUE_TIER_P3},
		{1, 0, types.QueueTier_QUEUE_TIER_P2},
		{0, 60_000_000 * to1, types.QueueTier_QUEUE_TIER_P2},
		{10_000_000*to1 - 1, 1, types.QueueTier_QUEUE_TIER_P2},
		{10_000_000 * to1, 0, types.QueueTier_QUEUE_TIER_P1},
		{50_000_000*to1 - 1, 1, types.QueueTier_QUEUE_TIER_P1},
		{50_000_000 * to1, 0, types.QueueTier_QUEUE_TIER_P0},
	} {
		tier, err := queueTier(params, types.ChannelStake{Real: shared.NewAmount(tc.real), Bootstrap: shared.NewAmount(tc.bootstrap)})
		require.NoError(t, err)
		require.Equal(t, tc.want, tier, "%+v", tc)
	}
}

func TestDisabledChainWritesNoChannelRows(t *testing.T) {
	f := newFixture(t)
	a, b := f.account(1, 1_000), f.account(2, 0)
	f.host.enabled = false
	before := f.store()
	amount := shared.NewAmount(1)
	calls := map[string]func() error{
		"DepositRealStake": func() error { _, err := f.deposit(a, "", 1); return err },
		"RequestUnbond":    func() error { _, err := f.unbond(a, 1); return err },
		"WithdrawUnbonded": func() error {
			_, err := f.msgs.WithdrawUnbonded(f.ctx, &types.MsgWithdrawUnbonded{OwnerAddress: a})
			return err
		},
		"ProposePayer": func() error {
			_, err := f.msgs.ProposePayer(f.ctx, &types.MsgProposePayer{ChannelAddress: a, PayerAddress: b})
			return err
		},
		"AcceptPayer": func() error { _, err := f.accept(a, b); return err },
		"UnbindPayer": func() error { _, err := f.unbind(a, a, b); return err },
		"UpdateStakebookParams": func() error {
			_, err := f.msgs.UpdateStakebookParams(f.ctx, &types.MsgUpdateStakebookParams{Params: types.DefaultParams()})
			return err
		},
		"operator roles": func() error {
			_, err := f.msgs.DepositRealStake(f.ctx, &types.MsgDepositRealStake{DepositorAddress: a, Role: types.StakeRole_STAKE_ROLE_GATEWAY, Amount: amount})
			return err
		},
	}
	for name, call := range calls {
		require.ErrorIs(t, call(), types.ErrDisabled, name)
	}
	owner, reserved := f.reserve(b, testDay, 10)
	require.Empty(t, owner)
	require.Zero(t, reserved)
	require.NoError(t, f.k.EndBlocker(f.ctx))
	require.Equal(t, before, f.store())
	require.Equal(t, uint64(1_000), f.balance(a))
	require.Empty(t, f.ctx.EventManager().Events())
}

// TestRandomChannelOperations checks money and quota after every step, against
// totals the test keeps itself.
func TestRandomChannelOperations(t *testing.T) {
	type hold struct {
		channel       string
		day, reserved uint64
	}
	for seed := int64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewSource(seed))
		f := newFixture(t)
		const accounts, perAccount = 6, uint64(100_000)
		all := []string{}
		for i := 0; i < accounts; i++ {
			all = append(all, f.account(i, perAccount))
		}
		pick := func() string { return all[rng.Intn(accounts)] }
		day := testDay
		holds := []hold{}
		held := map[string]map[uint64]uint64{}
		for step := 0; step < 400; step++ {
			switch rng.Intn(9) {
			case 0, 1:
				_, _ = f.deposit(pick(), pick(), uint64(rng.Intn(20_000)))
			case 2:
				_, _ = f.unbond(pick(), uint64(rng.Intn(20_000)))
			case 3:
				f.withdraw(pick())
			case 4:
				f.propose(pick(), pick())
			case 5:
				_, _ = f.accept(pick(), pick())
			case 6:
				sender := pick()
				_, _ = f.unbind(sender, pick(), sender)
			case 7:
				if owner, reserved := f.reserve(pick(), day, uint64(rng.Intn(500))); reserved > 0 {
					holds = append(holds, hold{owner, day, reserved})
					if held[owner] == nil {
						held[owner] = map[uint64]uint64{}
					}
					held[owner][day] += reserved
				}
			case 8:
				if len(holds) > 0 {
					i := rng.Intn(len(holds))
					h := holds[i]
					require.NoError(t, f.k.SettleQuota(f.ctx, h.channel, h.day, h.reserved, uint64(rng.Int63n(int64(h.reserved)+1))))
					held[h.channel][h.day] -= h.reserved
					holds = append(holds[:i], holds[i+1:]...)
				}
			}
			if rng.Intn(12) == 0 {
				day += uint64(rng.Intn(4))
				second := uint64(rng.Intn(int(secondsPerDay)))
				if day == testDay {
					second = 100 + uint64(step)
				}
				f.at(day, second)
			}
			f.endBlock()
			f.requireVotingPower()

			exported, err := f.k.ExportGenesis(f.ctx)
			require.NoError(t, err)
			booked := uint64(0)
			for _, stake := range exported.ChannelStakes {
				real, _, err := stakeSlots(stake)
				require.NoError(t, err)
				booked += real
				for _, entry := range stake.Unbonding {
					value, err := shared.ParseAmount(entry.Amount)
					require.NoError(t, err)
					booked += value
				}
			}
			require.Equal(t, f.host.balances[string(moduleAddress(types.ModuleName))], booked, "seed %d step %d", seed, step)
			total := booked
			for _, one := range all {
				total += f.balance(one)
			}
			require.Equal(t, accounts*perAccount, total)
			for _, row := range exported.ChannelDayUsages {
				usage, err := parseUsage(row)
				require.NoError(t, err, "used plus reserved stays within the highest quota")
				require.Equal(t, held[usage.channel][usage.day], usage.reserved)
				require.GreaterOrEqual(t, usage.day+1, day, "older days are pruned")
			}
		}
		f.requireRoundTrip()

		// Everything can leave.
		for _, one := range all {
			real, err := shared.ParseAmount(f.slot(one).Stake.Real)
			require.NoError(t, err)
			if real > 0 {
				_, err := f.unbond(one, real)
				require.NoError(t, err)
			}
		}
		f.at(day+15, 0)
		for _, one := range all {
			f.withdraw(one)
		}
		require.Zero(t, f.host.balances[string(moduleAddress(types.ModuleName))])
		f.requireVotingPower()
	}
}

func TestGenesisRefusesBrokenChannelRows(t *testing.T) {
	f := newFixture(t)
	a, b := f.account(1, 0), f.account(2, 0)
	zero, one := shared.NewAmount(0), shared.NewAmount(1)
	entry := func(id uint64) types.UnbondingEntry {
		return types.UnbondingEntry{Id: id, Amount: one, StartTime: 1, MatureTime: 2}
	}
	stake := func(owner string, entries ...types.UnbondingEntry) types.ChannelStake {
		return types.ChannelStake{ChannelAddress: owner, Real: one, Bootstrap: zero, Unbonding: entries}
	}
	for name, tc := range map[string]struct {
		change func(*types.GenesisState)
		want   string
	}{
		"id not issued":    {func(gs *types.GenesisState) { gs.ChannelStakes = []types.ChannelStake{stake(a, entry(9))} }, "next_unbonding_id"},
		"ids out of order": {func(gs *types.GenesisState) { gs.ChannelStakes = []types.ChannelStake{stake(a, entry(2), entry(1))} }, "ascend"},
		"id twice": {func(gs *types.GenesisState) {
			gs.ChannelStakes = []types.ChannelStake{stake(a, entry(1)), stake(b, entry(1))}
		}, "duplicate id"},
		"empty entry": {func(gs *types.GenesisState) {
			gs.ChannelStakes = []types.ChannelStake{stake(a, types.UnbondingEntry{Id: 1, Amount: zero})}
		}, "positive"},
		"matures before it starts": {func(gs *types.GenesisState) {
			gs.ChannelStakes = []types.ChannelStake{stake(a, types.UnbondingEntry{Id: 1, Amount: one, StartTime: 2, MatureTime: 1})}
		}, "mature_time"},
		"channel twice": {func(gs *types.GenesisState) { gs.ChannelStakes = []types.ChannelStake{stake(a), stake(a)} }, "duplicate key"},
		"usage above the highest quota": {func(gs *types.GenesisState) {
			gs.ChannelDayUsages = []types.ChannelDayUsage{{ChannelAddress: a, Day: 1, Used: one, Reserved: one, HighestQuota: one}}
		}, "highest_quota"},
		"binding to nothing": {func(gs *types.GenesisState) { gs.PayerBindings = []types.PayerBinding{{PayerAddress: a}} }, "differ"},
		"bad address": {func(gs *types.GenesisState) {
			gs.PayerBindings = []types.PayerBinding{{PayerAddress: a, ChannelAddress: "x"}}
		}, "address"},
	} {
		t.Run(name, func(t *testing.T) {
			gs := types.DefaultGenesis()
			gs.NextUnbondingId = 5
			tc.change(gs)
			fresh := newFixtureWithHub(t, f.host, f.host)
			require.ErrorContains(t, fresh.k.InitGenesis(fresh.ctx, *gs), tc.want)
		})
	}
}

func TestPositions(t *testing.T) {
	f := newFixture(t)
	owner := f.account(1, 1_000)
	_, err := f.deposit(owner, "", 600)
	require.NoError(t, err)
	_, err = f.unbond(owner, 200)
	require.NoError(t, err)
	query := NewQueryServerImpl(f.k)
	response, err := query.Positions(f.ctx, &types.QueryPositionsRequest{Address: owner})
	require.NoError(t, err)
	require.Equal(t, shared.NewAmount(400), response.Available)
	require.Equal(t, shared.NewAmount(200), response.UnbondingTotal)
	require.Len(t, response.Stakes, 1)
	require.Equal(t, channel, response.Stakes[0].Role)
	require.Equal(t, shared.NewAmount(400), response.Stakes[0].Real)
	require.Len(t, response.Stakes[0].Unbonding, 1)

	response, err = query.Positions(f.ctx, &types.QueryPositionsRequest{Address: f.account(2, 5)})
	require.NoError(t, err)
	require.Empty(t, response.Stakes)
	_, err = query.Positions(f.ctx, &types.QueryPositionsRequest{Address: "x"})
	require.Error(t, err)
	_, err = query.Positions(f.ctx, nil)
	require.Error(t, err)
}
