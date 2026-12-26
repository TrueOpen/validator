package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func authority(f *ledgerFixture) string {
	address, err := f.k.addressCodec.BytesToString(f.k.authority)
	require.NoError(f.t, err)
	return address
}

func (f *ledgerFixture) run(from, to uint64) {
	for day := from; day <= to; day++ {
		f.block(day)
	}
}

func (f *ledgerFixture) balance(row types.RewardRole, day uint64, holder sdk.AccAddress) types.RewardBalance {
	f.t.Helper()
	balance, err := f.k.RewardBalances.Get(f.last, collections.Join3(day, holder.String(), uint32(row)))
	require.NoError(f.t, err)
	return balance
}

func TestRewardsMatureAfterSevenDays(t *testing.T) {
	f := newLedger(t)
	f.addValidator(100, 1_000, 0, 500)
	f.block(testGenesisDay)
	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 100*to1, types.CheckerFee{Checker: who(20), Amount: 2 * to1}))
	f.run(testGenesisDay+1, testGenesisDay+6)
	require.Zero(t, f.bank.get(f.last, "supply"), "nothing is minted before the delay")
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, f.claim(who(20), 10).Status)

	f.block(testGenesisDay + 7)
	require.Equal(t, types.DayStatus_DAY_STATUS_MATURED, f.record(testGenesisDay).Status)
	require.Equal(t, uint64(300_031*to1+9_281_250), f.bank.get(f.last, "supply"))
	require.Equal(t, uint64(4_125_000), f.bank.get(f.last, who(200).String()))
	require.Equal(t, uint64(3_093_750), f.bank.get(f.last, who(201).String()))
	require.Equal(t, uint64(2_062_500), f.bank.get(f.last, who(202).String()))
	f.checkBooks()

	// Inference and checks of one node share the pool of the model.
	paid := f.claim(who(20), 10)
	require.Equal(t, uint32(1), paid.DaysClaimed)
	require.Zero(t, paid.DaysRemaining)
	require.InDelta(t, 29*to1, units(t, paid.Amount), 1)
	require.Equal(t, units(t, paid.Amount), f.bank.get(f.last, who(20).String()))
	require.Equal(t, uint64(2*to1), units(t, f.claim(who(10), 1).Amount))
	require.Equal(t, uint64(300_000*to1), units(t, f.claim(who(100), 1).Amount))
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, f.claim(who(20), 10).Status, "nothing is paid twice")
	f.checkBooks()
}

func TestClaimInPieces(t *testing.T) {
	f := newLedger(t)
	for day := testGenesisDay; day < testGenesisDay+5; day++ {
		f.block(day)
		f.send(f.order(1, 10, 20, 1_000*to1))
	}
	f.run(testGenesisDay+5, testGenesisDay+11)
	paid := f.claim(who(20), 2)
	require.Equal(t, uint32(2), paid.DaysClaimed)
	require.Equal(t, uint32(3), paid.DaysRemaining)
	paid = f.claim(who(20), 90)
	require.Equal(t, uint32(3), paid.DaysClaimed)
	require.Zero(t, paid.DaysRemaining)
	f.checkBooks()
	for _, days := range []uint32{0, 91} {
		_, err := NewMsgServerImpl(f.k).ClaimRewards(f.last, &types.MsgClaimRewards{ClaimerAddress: who(20).String(), MaxDays: days})
		require.ErrorIs(t, err, types.ErrInvalidRequest)
	}
}

// TestRewardsReplaceBootstrapFunds is the example of the design: 1,000 of
// bootstrap funds and a reward of 300 leave 700; a reward of 900 then replaces
// 700 and pays 200.
func TestRewardsReplaceBootstrapFunds(t *testing.T) {
	f := newLedger(t)
	f.block(testGenesisDay)
	f.bank.set(f.last, f.stakes.slot(who(10), 3), 1_000)
	f.send(f.order(1, 10, 20, 15_000)) // the gateway pool is 2% of it: 300
	f.block(testGenesisDay + 1)
	f.send(f.order(1, 10, 20, 45_000))
	f.block(testGenesisDay + 7)
	first := f.balance(types.RewardRole_REWARD_ROLE_GATEWAY, testGenesisDay, who(10))
	require.Equal(t, uint64(300), units(t, first.ConvertedAmount))
	require.Equal(t, uint64(700), f.bank.get(f.last, f.stakes.slot(who(10), 3)))
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, f.claim(who(10), 5).Status)
	f.run(testGenesisDay+8, testGenesisDay+9)
	second := f.balance(types.RewardRole_REWARD_ROLE_GATEWAY, testGenesisDay+1, who(10))
	require.Equal(t, uint64(700), units(t, second.ConvertedAmount))
	require.Zero(t, f.bank.get(f.last, f.stakes.slot(who(10), 3)))
	require.Equal(t, uint64(200), units(t, f.claim(who(10), 5).Amount))
	require.Equal(t, []uint64{testGenesisDay, testGenesisDay + 1}, f.stakes.replacedDays)
	f.checkBooks()
}

func TestCompoundingTakesWhatBootstrapLeaves(t *testing.T) {
	f := newLedger(t)
	f.stakes.compoundBps = 5_000
	f.block(testGenesisDay)
	f.bank.set(f.last, f.stakes.slot(who(10), 3), 100)
	f.send(f.order(1, 10, 20, 15_000))
	f.run(testGenesisDay+1, testGenesisDay+7)
	row := f.balance(types.RewardRole_REWARD_ROLE_GATEWAY, testGenesisDay, who(10))
	require.Equal(t, uint64(100), units(t, row.ConvertedAmount))
	require.Equal(t, uint64(100), units(t, row.CompoundedAmount))
	require.Equal(t, uint64(100), units(t, f.claim(who(10), 5).Amount))
	f.checkBooks()
}

// TestOneBadRowHoldsNobodyBack lets the stakebook fail for one payee.
func TestOneBadRowHoldsNobodyBack(t *testing.T) {
	f := newLedger(t)
	f.stakes.replaceErr[who(20).String()] = true
	f.bank.refuse[who(200).String()] = true
	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 1_000*to1))
	f.send(f.order(1, 10, 21, 1_000*to1))
	f.run(testGenesisDay+1, testGenesisDay+7)
	require.NotZero(t, units(t, f.claim(who(21), 1).Amount))
	_, err := NewMsgServerImpl(f.k).ClaimRewards(f.last, &types.MsgClaimRewards{ClaimerAddress: who(20).String(), MaxDays: 1})
	require.ErrorContains(t, err, "no stake book")
	vault, err := f.k.OverflowVault.Get(f.last)
	require.NoError(t, err)
	require.Equal(t, uint64(2_000*to1*33/100/8+2_000*to1*33/100*2/33), units(t, vault.Balance), "the team part and the unowned validator part")
	delete(f.stakes.replaceErr, who(20).String())
	require.NotZero(t, units(t, f.claim(who(20), 1).Amount))
	f.checkBooks()
}

func TestSweepIsBoundedPerBlock(t *testing.T) {
	f := newLedger(t)
	params := types.DefaultParams()
	params.MaxRewardRowsPerBlock, params.ClaimExpiryDays = 1, 1
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	f.block(testGenesisDay)
	for b := byte(20); b < 25; b++ {
		f.send(f.order(1, 10, b, 1_000*to1))
	}
	f.run(testGenesisDay+1, testGenesisDay+6)
	rows := func() (n int) {
		require.NoError(t, f.k.RewardBalances.Walk(f.last, nil, func(collections.Triple[uint64, string, uint32], types.RewardBalance) (bool, error) {
			n++
			return false, nil
		}))
		return n
	}
	for i := 1; i <= 6; i++ {
		f.block(testGenesisDay + 7)
		require.Equal(t, i, rows())
		f.checkBooks()
	}
	for i := 0; i < 40; i++ {
		f.block(testGenesisDay + 8)
	}
	require.Zero(t, rows(), "the expired rows are gone")
	for _, count := range []func() bool{
		func() bool {
			has, _ := f.k.DayPayees.Has(f.last, collections.Join3(testGenesisDay, who(20).String(), uint32(1)))
			return has
		},
		func() bool {
			has, _ := f.k.PayeeDays.Has(f.last, collections.Join3(who(20).String(), testGenesisDay, uint32(1)))
			return has
		},
	} {
		require.False(t, count())
	}
	gs, err := f.k.ExportGenesis(f.last)
	require.NoError(t, err)
	require.Empty(t, gs.DayPayeeWeights)
	require.Empty(t, gs.DayDispatchFlows)
	f.checkBooks()
}

func TestUnclaimedRewardsExpireIntoTheVault(t *testing.T) {
	f := newLedger(t)
	info := f.addValidator(101, 1_000, 3_000, 500)
	info.shares[who(150).String()] = "1000"
	f.block(testGenesisDay)
	f.cash(1_000)
	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 100*to1))
	f.run(testGenesisDay+1, testGenesisDay+8)
	f.claim(who(10), 1)
	delegated := units(t, f.validatorRow(testGenesisDay, 101).DelegatorMinted)
	taken := f.claim(who(150), 1)
	require.Equal(t, delegated/3, units(t, taken.Amount)-units(t, taken.CashAmount))
	before, err := f.k.OverflowVault.Get(f.last)
	require.NoError(t, err)
	f.run(testGenesisDay+9, testGenesisDay+96)
	oldest, err := f.k.OldestClaimableDay(f.last)
	require.NoError(t, err)
	require.Equal(t, testGenesisDay, oldest)
	require.NotZero(t, units(t, f.balance(types.RewardRole_REWARD_ROLE_INFERENCE, testGenesisDay, who(20)).Amount))
	f.block(testGenesisDay + 97)
	oldest, err = f.k.OldestClaimableDay(f.last)
	require.NoError(t, err)
	require.Equal(t, testGenesisDay+1, oldest)
	_, err = f.k.RewardBalances.Get(f.last, collections.Join3(testGenesisDay, who(20).String(), uint32(types.RewardRole_REWARD_ROLE_INFERENCE)))
	require.ErrorIs(t, err, collections.ErrNotFound)
	_, err = f.k.ValidatorDayRewards.Get(f.last, collections.Join(testGenesisDay, who(101).String()))
	require.ErrorIs(t, err, collections.ErrNotFound)
	after, err := f.k.OverflowVault.Get(f.last)
	require.NoError(t, err)
	require.Greater(t, units(t, after.Balance), units(t, before.Balance)+29*to1)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, f.claim(who(20), 90).Status)
	f.checkBooks()

	// The position of a delegator that slept through the expiry skips the day.
	paid := f.claim(who(150), 90)
	require.Equal(t, uint32(90), paid.DaysClaimed)
	f.checkBooks()
}

// TestSharesBeyondTheSnapshotLockNothing gives two delegators more shares than
// the total of the day: the later claim gets what is left.
func TestSharesBeyondTheSnapshotLockNothing(t *testing.T) {
	f := newLedger(t)
	info := f.addValidator(101, 1_000, 3_000, 500)
	info.shares[who(150).String()], info.shares[who(151).String()] = "2000", "2000"
	f.block(testGenesisDay)
	f.cash(1_000)
	f.block(testGenesisDay)
	f.run(testGenesisDay+1, testGenesisDay+7)
	row := f.validatorRow(testGenesisDay, 101)
	first, second := f.claim(who(150), 1), f.claim(who(151), 1)
	require.Equal(t, sum(t, row.DelegatorMinted, row.DelegatorCash), sum(t, first.Amount, second.Amount))
	require.Less(t, units(t, second.Amount), units(t, first.Amount))
	f.checkBooks()
}

func TestForfeitedRewardsGoToTheVault(t *testing.T) {
	for name, withDelegators := range map[string]bool{"delegators keep theirs": false, "delegators lose theirs": true} {
		t.Run(name, func(t *testing.T) {
			f := newLedger(t)
			params := types.DefaultParams()
			params.ForfeitDelegatorRewards = withDelegators
			require.NoError(t, f.k.Params.Set(f.ctx, params))
			info := f.addValidator(101, 1_000, 3_000, 500)
			info.shares[who(150).String()] = "3000"
			f.block(testGenesisDay)
			f.cash(1_000)
			f.block(testGenesisDay)
			f.send(f.order(1, 10, 20, 100*to1))
			f.send(f.order(1, 10, 21, 100*to1))
			f.block(testGenesisDay + 1)
			// taken after the day is published: the shares of the others stay
			honest, err := f.k.earnedReward(f.last, testGenesisDay, who(21).String(), types.RewardRole_REWARD_ROLE_INFERENCE)
			require.NoError(t, err)
			found, err := f.k.ForfeitDayReward(f.last, testGenesisDay, who(20), types.RewardRole_REWARD_ROLE_INFERENCE)
			require.NoError(t, err)
			require.True(t, found)
			found, err = f.k.ForfeitDayReward(f.last, testGenesisDay, who(20), types.RewardRole_REWARD_ROLE_GATEWAY)
			require.NoError(t, err)
			require.False(t, found)
			_, err = f.k.ForfeitDayReward(f.last, testGenesisDay, who(101), types.RewardRole_REWARD_ROLE_VALIDATOR)
			require.NoError(t, err)
			_, err = f.k.ForfeitDayReward(f.last, testGenesisDay-1, who(101), types.RewardRole_REWARD_ROLE_VALIDATOR)
			require.ErrorIs(t, err, types.ErrDayNotFound)

			f.run(testGenesisDay+2, testGenesisDay+7)
			f.checkBooks()
			require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, f.claim(who(20), 1).Status)
			require.Equal(t, honest.amount, units(t, f.claim(who(21), 1).Amount), "nothing is shared among the others")
			validator := f.claim(who(101), 1)
			require.Equal(t, validator.Amount, validator.CashAmount, "only the fees, which are not taken")
			row := f.validatorRow(testGenesisDay, 101)
			delegated := units(t, row.DelegatorMinted)
			require.NotZero(t, delegated)
			paid := f.claim(who(150), 1)
			vault, err := f.k.OverflowVault.Get(f.last)
			require.NoError(t, err)
			want := honest.amount + units(t, row.MintedAmount) - delegated
			if withDelegators {
				require.Equal(t, paid.Amount, paid.CashAmount)
				want += delegated
			} else {
				require.Equal(t, delegated, units(t, paid.Amount)-units(t, paid.CashAmount))
			}
			require.Equal(t, want, units(t, vault.Balance))
			_, err = f.k.ForfeitDayReward(f.last, testGenesisDay, who(21), types.RewardRole_REWARD_ROLE_INFERENCE)
			require.ErrorIs(t, err, types.ErrDayMatured)
			f.checkBooks()
		})
	}
}

func TestParamsUpdateAppliesFromTheNextDay(t *testing.T) {
	f := newLedger(t)
	f.addValidator(100, 1_000, 0, 500)
	f.run(testGenesisDay, testGenesisDay+29)
	server := NewMsgServerImpl(f.k)
	params := types.DefaultParams()
	params.EmissionRatePpm = 100_000
	floor := shared.NewAmount(50_000 * to1)
	message := func() *types.MsgUpdateEmissionParams {
		return &types.MsgUpdateEmissionParams{Authority: authority(f), ExpectedVersion: 1, Params: params, ValidatorFloor: &floor}
	}
	for name, tc := range map[string]struct {
		mutate func(*types.MsgUpdateEmissionParams)
		want   error
	}{
		"authority": {func(m *types.MsgUpdateEmissionParams) { m.Authority = who(1).String() }, types.ErrInvalidAuthority},
		"version":   {func(m *types.MsgUpdateEmissionParams) { m.ExpectedVersion = 2 }, types.ErrVersionMismatch},
		"params":    {func(m *types.MsgUpdateEmissionParams) { m.Params.EmissionRatePpm = 0 }, types.ErrInvalidParams},
		"floor zero": {func(m *types.MsgUpdateEmissionParams) {
			zero := shared.NewAmount(0)
			m.ValidatorFloor = &zero
		}, types.ErrInvalidParams},
		"floor too large": {func(m *types.MsgUpdateEmissionParams) {
			huge := shared.NewAmount(types.MaxSupplySideMint + 1)
			m.ValidatorFloor = &huge
		}, types.ErrInvalidParams},
	} {
		request := message()
		tc.mutate(request)
		_, err := server.UpdateEmissionParams(f.last, request)
		require.ErrorIs(t, err, tc.want, name)
	}
	response, err := server.UpdateEmissionParams(f.last, message())
	require.NoError(t, err)
	require.Equal(t, testGenesisDay+30, response.EffectiveDay)
	_, err = server.UpdateEmissionParams(f.last, message())
	require.ErrorIs(t, err, types.ErrParamsPending)

	f.send(f.order(1, 10, 20, 100*to1))
	f.block(testGenesisDay + 30) // also the first day of the second period
	f.block(testGenesisDay + 30)
	require.Equal(t, uint32(330_000), f.record(testGenesisDay+29).Params.EmissionRatePpm)
	require.Equal(t, uint64(300_000*to1), units(t, f.record(testGenesisDay+29).ValidatorFloor))
	require.Equal(t, uint64(33*to1), units(t, f.record(testGenesisDay+29).Pay))
	f.send(f.order(1, 10, 20, 100*to1))
	f.run(testGenesisDay+31, testGenesisDay+61)
	changed := f.record(testGenesisDay + 30)
	require.Equal(t, uint64(2), changed.ParamsVersion)
	require.Equal(t, uint64(10*to1), units(t, changed.Pay))
	require.Equal(t, uint64(50_000*to1), units(t, changed.ValidatorFloor), "the new floor is in force undecayed")
	require.Equal(t, uint64(48_500*to1), units(t, f.record(testGenesisDay+60).ValidatorFloor), "and decays from then on")
	pending, err := f.k.NextValidatorFloor.Has(f.last)
	require.NoError(t, err)
	require.False(t, pending)
	f.checkBooks()
}

func TestSpendOverflowVault(t *testing.T) {
	f := newLedger(t)
	params := types.DefaultParams()
	params.OverflowAnnualSpendCap = shared.NewAmount(1_000)
	require.NoError(t, f.k.Params.Set(f.ctx, params))
	f.block(testGenesisDay)
	f.bank.set(f.last, "supply", 5_000)
	f.bank.set(f.last, types.OverflowVaultModuleName, 5_000)
	require.NoError(t, f.k.MintLedger.Set(f.last, types.MintTotals{Genesis: 5_000}.Ledger()))
	require.NoError(t, f.k.bookVault(f.last, 5_000))
	server := NewMsgServerImpl(f.k)
	message := func(amount uint64) *types.MsgSpendOverflowVault {
		return &types.MsgSpendOverflowVault{Authority: authority(f), RecipientAddress: who(7).String(), Amount: shared.NewAmount(amount), Purpose: "audit"}
	}
	for name, tc := range map[string]struct {
		mutate func(*types.MsgSpendOverflowVault)
		want   error
	}{
		"authority": {func(m *types.MsgSpendOverflowVault) { m.Authority = who(7).String() }, types.ErrInvalidAuthority},
		"zero":      {func(m *types.MsgSpendOverflowVault) { m.Amount = shared.NewAmount(0) }, types.ErrInvalidRequest},
		"purpose":   {func(m *types.MsgSpendOverflowVault) { m.Purpose = "" }, types.ErrInvalidRequest},
		"recipient": {func(m *types.MsgSpendOverflowVault) { m.RecipientAddress = "x" }, types.ErrInvalidRequest},
		"cap":       {func(m *types.MsgSpendOverflowVault) { m.Amount = shared.NewAmount(1_001) }, types.ErrVaultLimit},
		"balance":   {func(m *types.MsgSpendOverflowVault) { m.Amount = shared.NewAmount(5_001) }, types.ErrVaultLimit},
	} {
		request := message(1)
		tc.mutate(request)
		_, err := server.SpendOverflowVault(f.last, request)
		require.ErrorIs(t, err, tc.want, name)
	}
	response, err := server.SpendOverflowVault(f.last, message(1_000))
	require.NoError(t, err)
	require.Equal(t, uint64(1_000), units(t, response.SpentInYear))
	_, err = server.SpendOverflowVault(f.last, message(1))
	require.ErrorIs(t, err, types.ErrVaultLimit)
	_, err = server.SpendOverflowVault(f.at(testGenesisDay+364, 0), message(1))
	require.ErrorIs(t, err, types.ErrVaultLimit)
	response, err = server.SpendOverflowVault(f.at(testGenesisDay+365, 0), message(10))
	require.NoError(t, err)
	require.Equal(t, uint64(10), units(t, response.SpentInYear), "a new year starts from zero")
	require.Equal(t, uint64(1_010), f.bank.get(f.last, who(7).String()))
	f.checkBooks()
}

func TestBuilderPayeeChangesInTwoSteps(t *testing.T) {
	f := newLedger(t)
	server := NewMsgServerImpl(f.k)
	team := types.BuilderCategory_BUILDER_CATEGORY_TEAM
	propose := func(from, to string, category types.BuilderCategory) error {
		_, err := server.ProposeBuilderPayee(f.ctx, &types.MsgProposeBuilderPayee{PayeeAddress: from, NewPayeeAddress: to, Category: category})
		return err
	}
	accept := func(by string) error {
		_, err := server.AcceptBuilderPayee(f.ctx, &types.MsgAcceptBuilderPayee{NewPayeeAddress: by, Category: team})
		return err
	}
	current, next, stranger := who(200).String(), who(210).String(), who(211).String()
	require.ErrorIs(t, propose(stranger, next, team), types.ErrNotPayee)
	require.ErrorIs(t, propose(current, current, team), types.ErrInvalidRequest)
	require.ErrorIs(t, propose(current, "x", team), types.ErrInvalidRequest)
	require.ErrorIs(t, propose(current, next, 0), types.ErrInvalidRequest)
	require.ErrorIs(t, accept(next), types.ErrNotPayee)
	require.NoError(t, propose(current, stranger, team))
	require.NoError(t, propose(current, next, team))
	require.ErrorIs(t, accept(stranger), types.ErrNotPayee, "the later proposal replaced the first")

	f.block(testGenesisDay)
	f.send(f.order(1, 10, 20, 100*to1))
	f.block(testGenesisDay + 1)
	f.send(f.order(1, 10, 20, 100*to1))
	f.run(testGenesisDay+2, testGenesisDay+7)
	require.Equal(t, uint64(4_125_000), f.bank.get(f.last, current), "paid until the new payee accepts")
	require.NoError(t, accept(next))
	require.ErrorIs(t, accept(next), types.ErrNotPayee)
	f.block(testGenesisDay + 8)
	require.Equal(t, uint64(4_125_000), f.bank.get(f.last, current))
	require.Equal(t, uint64(4_125_000), f.bank.get(f.last, next))
	f.checkBooks()
}

// TestDisabledChainWritesNothing covers a chain without the native token.
func TestDisabledChainWritesNothing(t *testing.T) {
	f := newLedger(t)
	f.last = f.at(testGenesisDay, 0)
	before := exported(t, f)
	f.bank.disabled = true
	require.NoError(t, f.k.BeginBlocker(f.last))
	server, ctx := NewMsgServerImpl(f.k), f.last
	calls := map[string]func() error{
		"claim":  func() error { _, err := server.ClaimRewards(ctx, &types.MsgClaimRewards{}); return err },
		"params": func() error { _, err := server.UpdateEmissionParams(ctx, &types.MsgUpdateEmissionParams{}); return err },
		"vault":  func() error { _, err := server.SpendOverflowVault(ctx, &types.MsgSpendOverflowVault{}); return err },
		"propose": func() error {
			_, err := server.ProposeBuilderPayee(ctx, &types.MsgProposeBuilderPayee{})
			return err
		},
		"accept":      func() error { _, err := server.AcceptBuilderPayee(ctx, &types.MsgAcceptBuilderPayee{}); return err },
		"propose for": func() error { return f.k.ProposeBuilderPayeeFor(ctx, who(1), 1, who(2)) },
		"accept for":  func() error { return f.k.AcceptBuilderPayeeFor(ctx, who(1), 1) },
		"order":       func() error { return f.k.OnOrderFinal(ctx, types.OrderFlow{}) },
		"cash":        func() error { return f.k.CreditValidatorCash(ctx, 1) },
		"forfeit":     func() error { _, err := f.k.ForfeitDayReward(ctx, 1, who(1), 1); return err },
	}
	for name, call := range calls {
		require.ErrorIs(t, call(), types.ErrDisabled, name)
	}
	require.Equal(t, before, exported(t, f))
	require.Empty(t, ctx.EventManager().Events())
}

func TestLedgerQueries(t *testing.T) {
	f := newLedger(t)
	info := f.addValidator(101, 1_000, 3_000, 500)
	info.shares[who(150).String()] = "3000"
	for day := testGenesisDay; day < testGenesisDay+9; day++ {
		f.block(day)
		f.cash(100)
		f.block(day)
		f.send(f.order(1, 10, 20, 100*to1))
	}
	f.block(testGenesisDay + 9)
	query, ctx := NewQueryServerImpl(f.k), f.last

	bucket, err := query.Bucket(ctx, &types.QueryBucketRequest{})
	require.NoError(t, err)
	require.Equal(t, testGenesisDay+8, bucket.Bucket.Day)
	require.Equal(t, uint64(60*13_440_000*to1), units(t, bucket.Capacity))

	day, err := query.DayRecord(ctx, &types.QueryDayRecordRequest{Day: testGenesisDay})
	require.NoError(t, err)
	require.Len(t, day.ModelFlows, 1)
	_, err = query.DayRecord(ctx, &types.QueryDayRecordRequest{Day: 1})
	require.ErrorContains(t, err, "NotFound")

	page, err := query.DayRecords(ctx, &types.QueryDayRecordsRequest{Limit: 6})
	require.NoError(t, err)
	require.Len(t, page.Records, 6)
	require.Equal(t, testGenesisDay+9, page.Records[0].Day)
	page, err = query.DayRecords(ctx, &types.QueryDayRecordsRequest{Limit: 6, StartBefore: page.Next})
	require.NoError(t, err)
	require.Len(t, page.Records, 4)
	require.Zero(t, page.Next)
	_, err = query.DayRecords(ctx, &types.QueryDayRecordsRequest{Limit: 201})
	require.Error(t, err)

	payees, err := query.BuilderPayees(ctx, &types.QueryBuilderPayeesRequest{})
	require.NoError(t, err)
	require.Len(t, payees.Payees, 3)
	reward, err := query.ValidatorDayReward(ctx, &types.QueryValidatorDayRewardRequest{Day: testGenesisDay, ValidatorAddress: who(101).String()})
	require.NoError(t, err)
	require.NotZero(t, units(t, reward.Reward.MintedAmount))

	for _, holder := range []sdk.AccAddress{who(20), who(101), who(150), who(10)} {
		rewards, err := query.Rewards(ctx, &types.QueryRewardsRequest{Address: holder.String()})
		require.NoError(t, err)
		require.Len(t, rewards.Rewards, 9)
		require.Equal(t, types.RewardState_REWARD_STATE_PENDING, rewards.Rewards[0].State)
		require.Equal(t, types.RewardState_REWARD_STATE_CLAIMABLE, rewards.Rewards[8].State)
		require.Equal(t, (testGenesisDay+7)*secondsPerDay, rewards.Rewards[8].MatureTime)
		first, err := query.Rewards(ctx, &types.QueryRewardsRequest{Address: holder.String(), Limit: 4})
		require.NoError(t, err)
		require.Len(t, first.Rewards, 4)
		require.Equal(t, rewards.TotalClaimable, first.TotalClaimable, "the totals cover every day")
		rest, err := query.Rewards(ctx, &types.QueryRewardsRequest{Address: holder.String(), StartBefore: first.Next})
		require.NoError(t, err)
		require.Equal(t, rewards.Rewards, append(first.Rewards, rest.Rewards...))

		branch, _ := ctx.CacheContext()
		paid, err := NewMsgServerImpl(f.k).ClaimRewards(branch, &types.MsgClaimRewards{ClaimerAddress: holder.String(), MaxDays: 90})
		require.NoError(t, err)
		require.Equal(t, sum(t, rewards.TotalClaimable, rewards.ClaimableCash), units(t, paid.Amount), "the query and the claim agree")
		after, err := NewQueryServerImpl(f.k).Rewards(branch, &types.QueryRewardsRequest{Address: holder.String()})
		require.NoError(t, err)
		require.Zero(t, units(t, after.TotalClaimable))
		require.Zero(t, units(t, after.ClaimableCash))
		require.Equal(t, types.RewardState_REWARD_STATE_CLAIMED, after.Rewards[8].State)
		require.Equal(t, rewards.TotalPending, after.TotalPending)
	}

	// The fixture reports 3 uto1 in the liquidity custody.
	supply, err := query.Supply(ctx, &types.QuerySupplyRequest{})
	require.NoError(t, err)
	unclaimed := f.bank.get(ctx, types.ModuleName) + f.bank.get(ctx, types.ValidatorCashModuleName)
	require.Equal(t, unclaimed, units(t, supply.UnclaimedRewards))
	require.Equal(t, f.bank.get(ctx, "supply")-unclaimed-f.bank.get(ctx, types.OverflowVaultModuleName)-3, units(t, supply.Circulating))
	require.Zero(t, units(t, supply.Burned))
}
