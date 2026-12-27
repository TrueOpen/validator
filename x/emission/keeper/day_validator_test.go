package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func (f *ledgerFixture) validatorRow(day uint64, b byte) types.ValidatorDayReward {
	f.t.Helper()
	row, err := f.k.ValidatorDayRewards.Get(f.last, collections.Join(day, who(b).String()))
	require.NoError(f.t, err)
	return row
}

func TestValidatorPoolIsSplitInTwoParts(t *testing.T) {
	f := newLedger(t)
	alone := f.addValidator(100, 1_000, 0, 500)
	taken := f.addValidator(101, 1_000, 3_000, 1_000)
	over := f.addValidator(102, 1_000, 90_000, 1_000)
	f.block(testGenesisDay)
	// 100 signs four blocks, the others two each.
	f.blockSignedBy(testGenesisDay, alone, taken, over)
	f.blockSignedBy(testGenesisDay, alone, taken, over)
	f.blockSignedBy(testGenesisDay, alone)
	f.blockSignedBy(testGenesisDay+1, alone)

	record := f.record(testGenesisDay)
	require.Equal(t, uint64(8), record.ValidatorTotalWeight)
	// 4*1000 + 2*4000 + 2*11000: delegations count up to ten times the own stake
	require.Equal(t, "34000", record.ValidatorTotalStakeWeight)
	half := uint64(150_000 * to1)
	first, second := f.validatorRow(testGenesisDay, 100), f.validatorRow(testGenesisDay, 101)
	require.Equal(t, half/2, units(t, first.MintedEqualAmount))
	require.Equal(t, half/2+half*4/34, units(t, first.MintedAmount))
	require.Zero(t, units(t, first.DelegatorMinted))
	require.Equal(t, half/4, units(t, second.MintedEqualAmount))
	stake := half * 8 / 34
	require.Equal(t, half/4+stake, units(t, second.MintedAmount))
	gross := stake * 3 / 4
	require.Equal(t, gross-(gross+9)/10, units(t, second.DelegatorMinted))
	f.checkBooks()
}

func TestValidatorCashIsDividedPerBlock(t *testing.T) {
	f := newLedger(t)
	f.addValidator(100, 1_000, 0, 500)
	delegated := f.addValidator(101, 1_000, 3_000, 0)
	delegated.shares[who(150).String()] = "1000"
	late := f.addValidator(102, 1_000, 0, 0)
	late.joined = testGenesisDay + 1
	f.block(testGenesisDay)
	for i := 0; i < 100; i++ {
		f.cash(10)
		f.block(testGenesisDay)
	}
	// per block: equal 5 -> 2 each; stake 5 -> 1 and 4
	first, second := f.validatorRow(testGenesisDay, 100), f.validatorRow(testGenesisDay, 101)
	require.Greater(t, units(t, second.CashAmount), units(t, first.CashAmount))
	stake := units(t, second.CashAmount) - units(t, second.CashEqualAmount)
	require.Equal(t, stake*3/4, units(t, second.DelegatorCash), "the delegators' part follows the total of the day, not each block")
	require.Equal(t, uint64(1_000), units(t, f.record(testGenesisDay).ValidatorCashAmount))
	_, err := f.k.ValidatorDayRewards.Get(f.last, collections.Join(testGenesisDay, who(102).String()))
	require.ErrorIs(t, err, collections.ErrNotFound, "a validator that joins during the day earns from the next")
	f.checkBooks()

	// The own part is claimable at once, the delegators' once the day is closed.
	require.Equal(t, units(t, first.CashAmount), units(t, f.claim(who(100), 1).CashAmount))
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, f.claim(who(150), 1).Status)
	f.block(testGenesisDay + 1)
	require.Equal(t, units(t, second.DelegatorCash)/3, units(t, f.claim(who(150), 1).CashAmount))
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, f.claim(who(150), 1).Status)
	f.checkBooks()
}

func TestWithoutSignersCashWaitsAndTheFloorStaysInTheBucket(t *testing.T) {
	f := newLedger(t)
	info := f.addValidator(100, 1_000, 0, 500)
	info.below = true
	f.block(testGenesisDay)
	f.cash(77)
	f.block(testGenesisDay)
	f.block(testGenesisDay + 1)
	record := f.record(testGenesisDay)
	require.Zero(t, units(t, record.ValidatorTopUp))
	require.Equal(t, uint64(300_000*to1), units(t, record.ValidatorFloor))
	require.Equal(t, uint64(13_440_000*to1), units(t, record.WaterAfter))
	pool, err := f.k.ValidatorCashPool.Get(f.last)
	require.NoError(t, err)
	require.Equal(t, uint64(77), units(t, pool.Balance))

	// With flow the validators' part of the pay has no owner and is sealed.
	f.send(f.order(1, 10, 20, 100*to1))
	for day := testGenesisDay + 2; day < testGenesisDay+9; day++ {
		f.block(day)
	}
	vault, err := f.k.OverflowVault.Get(f.last)
	require.NoError(t, err)
	require.Equal(t, uint64(2*to1), units(t, vault.Balance))
	f.checkBooks()
}

func TestValidatorRowsAreRetriedOnTheirDay(t *testing.T) {
	f := newLedger(t)
	f.addValidator(100, 1_000, 0, 500)
	f.stakes.snapshotErr = true
	f.block(testGenesisDay)
	f.stakes.snapshotErr = false
	f.block(testGenesisDay)
	f.block(testGenesisDay)
	f.block(testGenesisDay + 1)
	require.Equal(t, uint64(2), f.record(testGenesisDay).ValidatorTotalWeight)
	f.checkBooks()
}

// TestOneBadValidatorCostsNobodyElse gives one validator a book that cannot be
// read, then a row that cannot be divided.
func TestOneBadValidatorCostsNobodyElse(t *testing.T) {
	f := newLedger(t)
	f.addValidator(100, 1_000, 0, 500)
	broken := f.addValidator(101, 1_000, 0, 500)
	f.stakes.badSnapshot[broken.validator.String()] = true
	f.block(testGenesisDay)
	require.Contains(t, f.failures()[0], broken.validator.String())
	f.cash(1_000)
	f.block(testGenesisDay)
	require.Equal(t, uint64(1_000), units(t, f.validatorRow(testGenesisDay, 100).CashAmount))

	delete(f.stakes.badSnapshot, broken.validator.String())
	f.block(testGenesisDay)
	f.block(testGenesisDay)
	require.Empty(t, f.failures())
	row := f.validatorRow(testGenesisDay, 101)
	row.TotalShares = "broken"
	require.NoError(t, f.k.ValidatorDayRewards.Set(f.last, collections.Join(testGenesisDay, who(101).String()), row))
	f.block(testGenesisDay)
	require.Len(t, f.failures(), 1)
	f.block(testGenesisDay + 1)
	record := f.record(testGenesisDay)
	require.Equal(t, types.DayStatus_DAY_STATUS_PUBLISHED, record.Status)
	require.Equal(t, uint64(5), record.ValidatorTotalWeight)
	require.Equal(t, uint64(300_000*to1), units(t, f.validatorRow(testGenesisDay, 100).MintedAmount))
}
