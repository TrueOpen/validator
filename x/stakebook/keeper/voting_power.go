package keeper

import (
	"context"
	"errors"
	"fmt"
	"math"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// CustodyReader tells custody accounts, which never have voting power, from
// others.
type CustodyReader interface {
	IsCustodyAccount(ctx context.Context, addr sdk.AccAddress) (bool, error)
}

// ProposalReader reads x/gov. IsProposalOpen is true during the deposit and
// the voting period and false for a proposal x/gov does not know.
type ProposalReader interface {
	IsProposalOpen(ctx context.Context, proposalID uint64) (bool, error)
}

// votingWiring holds what depinject cannot give, because custody and the gov
// hooks depend on this module. All copies of the keeper share it.
type votingWiring struct {
	custody   CustodyReader
	proposals ProposalReader
	source    ProposalSource
}

// SetVotingReaders is called once while the app is built.
func (k Keeper) SetVotingReaders(custody CustodyReader, proposals ProposalReader) {
	k.votingWiring.custody, k.votingWiring.proposals = custody, proposals
}

// CheckVotingWiring fails when the app forgot SetVotingReaders. Without the
// readers a cancelled proposal, for which x/gov calls no hook, keeps every
// later checkpoint in the store.
func (k Keeper) CheckVotingWiring() error {
	if k.votingWiring.custody == nil || k.votingWiring.proposals == nil {
		return fmt.Errorf("stakebook: SetVotingReaders was not called")
	}
	return nil
}

// OnServiceBondChanged records a GPU node's active real bond. Bootstrap funds
// and unbonding amounts must not be in activeBond.
func (k Keeper) OnServiceBondChanged(ctx context.Context, operator sdk.AccAddress, activeBond uint64) error {
	return k.onRealStakeChanged(ctx, operator, types.VotingPowerSource_VOTING_POWER_SOURCE_GPU, "", activeBond, "")
}

// onRealStakeChanged records the real stake holder has from one source after a
// change, as absolute values. Every change calls it, including slashes. A
// delegation takes two calls: DELEGATION for the delegator (validator and
// shares, power zero) and DELEGATED_TO_VALIDATOR for the validator (delegated
// total and total shares). A slash of the delegated total needs only the second.
//
// Whatever the number of stakers, it writes at most 3 rows: the checkpoint, the
// total and a prune queue row. A stake that goes to zero writes one more.
func (k Keeper) onRealStakeChanged(ctx context.Context, holder sdk.AccAddress, source types.VotingPowerSource, validator string, power uint64, shares string) error {
	if !k.Enabled(ctx) {
		return nil
	}
	address, err := k.addressCodec.BytesToString(holder)
	if err != nil {
		return types.ErrInvalidVotingPower.Wrapf("holder: %v", err)
	}
	height := uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())
	row := types.VotingCheckpoint{
		Address: address, Height: height, Power: shared.NewAmount(power), Source: source, ValidatorAddress: validator, Shares: shares,
	}
	if row.Shares, err = checkVotingRow(row); err != nil {
		return err
	}
	if validator != "" {
		raw, err := k.addressCodec.StringToBytes(validator)
		if err != nil {
			return types.ErrInvalidVotingPower.Wrapf("validator: %v", err)
		}
		if row.ValidatorAddress, err = k.addressCodec.BytesToString(raw); err != nil {
			return types.ErrInvalidVotingPower.Wrapf("validator: %v", err)
		}
	}
	if k.votingWiring.custody != nil {
		custody, err := k.votingWiring.custody.IsCustodyAccount(ctx, holder)
		if err != nil {
			return err
		}
		if custody {
			row.Power = shared.NewAmount(0)
			if row.Shares != "" {
				row.Shares = "0"
			}
		}
	}

	previous, found, err := k.checkpointAt(ctx, row.Address, row.Source, row.ValidatorAddress, height)
	if err != nil {
		return err
	}
	if found && previous.Power == row.Power && previous.Shares == row.Shares || !found && emptyVotingRow(row) {
		return nil
	}
	if err := k.VotingCheckpoints.Set(ctx, votingKeyOf(row), row); err != nil {
		return err
	}
	if err := k.queueAfterChange(ctx, previous, found, row); err != nil {
		return err
	}
	if source == types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATION {
		return nil // counted once, in the validator's row
	}
	var before uint64
	if found {
		if before, err = shared.ParseAmount(previous.Power); err != nil {
			return err
		}
	}
	after, err := shared.ParseAmount(row.Power)
	if err != nil {
		return err
	}
	return k.changeTotal(ctx, height, before, after)
}

// queueAfterChange keeps one prune queue row for each checkpoint that a newer
// one replaces or that is empty.
func (k Keeper) queueAfterChange(ctx context.Context, previous types.VotingCheckpoint, found bool, row types.VotingCheckpoint) error {
	if found && previous.Height == row.Height {
		if emptyVotingRow(previous) && !emptyVotingRow(row) {
			return k.VotingPruneQueue.Remove(ctx, collections.Join(row.Height, votingKeyOf(row)))
		}
	} else if found && !emptyVotingRow(previous) {
		if err := k.queueCheckpoint(ctx, previous, row.Height); err != nil {
			return err
		}
	}
	if emptyVotingRow(row) {
		return k.queueCheckpoint(ctx, row, row.Height)
	}
	return nil
}

// queueCheckpoint lets row go once no read is below height. An empty row goes
// at its own height, after the row it replaced.
func (s VotingStore) queueCheckpoint(ctx context.Context, row types.VotingCheckpoint, height uint64) error {
	if emptyVotingRow(row) {
		height = row.Height
	}
	return s.VotingPruneQueue.Set(ctx, collections.Join(height, votingKeyOf(row)))
}

func (k Keeper) changeTotal(ctx context.Context, height, before, after uint64) error {
	if before == after {
		return nil
	}
	total, err := k.totalAt(ctx, height)
	if err != nil {
		return err
	}
	if total < before {
		return types.ErrVotingBook.Wrapf("the total %d is below a part of it, %d", total, before)
	}
	total -= before
	if after > math.MaxUint64-total {
		return types.ErrInvalidVotingPower.Wrap("the total voting power overflows")
	}
	return k.VotingTotalCheckpoints.Set(ctx, height, types.VotingTotalCheckpoint{Height: height, Power: shared.NewAmount(total + after)})
}

// checkpointAt returns the row in force at height.
func (s VotingStore) checkpointAt(ctx context.Context, address string, source types.VotingPowerSource, validator string, height uint64) (types.VotingCheckpoint, bool, error) {
	rows, err := s.VotingCheckpoints.Iterate(ctx, new(collections.Range[votingKey]).
		StartInclusive(collections.QuadSuperPrefix3[string, uint32, string, uint64](address, uint32(source), validator)).
		EndInclusive(collections.Join4(address, uint32(source), validator, height)).
		Descending())
	if err != nil {
		return types.VotingCheckpoint{}, false, err
	}
	defer rows.Close()
	if !rows.Valid() {
		return types.VotingCheckpoint{}, false, nil
	}
	row, err := rows.Value()
	return row, err == nil, err
}

// totalAt returns the total in force at height.
func (s VotingStore) totalAt(ctx context.Context, height uint64) (uint64, error) {
	rows, err := s.VotingTotalCheckpoints.Iterate(ctx, new(collections.Range[uint64]).EndInclusive(height).Descending())
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Valid() {
		return 0, nil
	}
	row, err := rows.Value()
	if err != nil {
		return 0, err
	}
	return shared.ParseAmount(row.Power)
}

// votingFloor is the lowest height a read may ask for: the block before the
// current one, which a proposal made now would use, or the oldest snapshot of
// an open proposal. It never goes down.
func (k Keeper) votingFloor(ctx context.Context) (uint64, error) {
	floor := uint64(max(sdk.UnwrapSDKContext(ctx).BlockHeight()-1, 0))
	oldest, found, err := firstVotingKey(ctx, k.OpenProposals, nil)
	if err != nil {
		return 0, err
	}
	if found {
		floor = min(floor, oldest.K1())
	}
	return floor, nil
}

func firstVotingKey[K any](ctx context.Context, keys collections.KeySet[K], ranger collections.Ranger[K]) (key K, found bool, err error) {
	rows, err := keys.Iterate(ctx, ranger)
	if err != nil {
		return key, false, err
	}
	defer rows.Close()
	if !rows.Valid() {
		return key, false, nil
	}
	key, err = rows.Key()
	return key, err == nil, err
}

// checkVotingHeight refuses a height whose rows are not final or may be gone,
// so that a missing row always means no power.
func (k Keeper) checkVotingHeight(ctx context.Context, height uint64) error {
	current := uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())
	floor, err := k.votingFloor(ctx)
	if err != nil {
		return err
	}
	if height < floor || height > current {
		return types.ErrVotingPowerUnavailable.Wrapf("height %d is outside [%d, %d]", height, floor, current)
	}
	return nil
}

// TotalVotingPowerAt is the total voting power at height.
func (k Keeper) TotalVotingPowerAt(ctx context.Context, height uint64) (uint64, error) {
	if err := k.checkVotingHeight(ctx, height); err != nil {
		return 0, err
	}
	return k.totalAt(ctx, height)
}

// VotingPowerAt is the voting power of holder at height from all sources. It
// includes the delegations a validator votes for by default, so the powers of
// all addresses add up to more than the total; a tally must take
// ProposalVoterPower instead.
func (k Keeper) VotingPowerAt(ctx context.Context, holder sdk.AccAddress, height uint64) (uint64, error) {
	powers, err := k.votingPowersAt(ctx, holder, height)
	if err != nil {
		return 0, err
	}
	return powers.sum()
}

// votingPowers is indexed by VotingPowerSource.
type votingPowers [7]uint64

func (p votingPowers) sum() (total uint64, err error) {
	for _, power := range p {
		if power > math.MaxUint64-total {
			return 0, types.ErrVotingBook.Wrap("the voting power of one address overflows")
		}
		total += power
	}
	return total, nil
}

func (k Keeper) votingPowersAt(ctx context.Context, holder sdk.AccAddress, height uint64) (powers votingPowers, err error) {
	if err := k.checkVotingHeight(ctx, height); err != nil {
		return powers, err
	}
	address, err := k.addressCodec.BytesToString(holder)
	if err != nil {
		return powers, err
	}
	for i := range powers {
		source := types.VotingPowerSource(i)
		switch source {
		case types.VotingPowerSource_VOTING_POWER_SOURCE_UNSPECIFIED:
		case types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATION:
			delegations, err := k.delegationPowersAt(ctx, address, height)
			if err != nil {
				return powers, err
			}
			for _, delegation := range delegations {
				if delegation.Power > math.MaxUint64-powers[i] {
					return powers, types.ErrVotingBook.Wrap("the delegated power of one address overflows")
				}
				powers[i] += delegation.Power
			}
		default:
			row, found, err := k.checkpointAt(ctx, address, source, "", height)
			if err != nil {
				return powers, err
			}
			if !found {
				continue
			}
			if powers[i], err = shared.ParseAmount(row.Power); err != nil {
				return powers, err
			}
		}
	}
	return powers, nil
}

// DelegationPower is the voting power a delegator has at one validator.
type DelegationPower struct {
	Validator string
	Power     uint64
}

// delegationPowersAt returns the delegations of address with power at height,
// ascending by validator. A validator's delegation to itself is left out: it
// votes for that power anyway, as the validator. The cost grows with the number
// of validators the address delegates to, not with the number of its rows.
func (k Keeper) delegationPowersAt(ctx context.Context, address string, height uint64) ([]DelegationPower, error) {
	var powers []DelegationPower
	source := uint32(types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATION)
	end := collections.QuadSuperPrefix[string, uint32, string, uint64](address, source+1)
	next := new(collections.Range[votingKey]).
		StartInclusive(collections.QuadSuperPrefix[string, uint32, string, uint64](address, source)).EndExclusive(end)
	for {
		validator, found, err := k.firstCheckpointValidator(ctx, next)
		if err != nil || !found {
			return powers, err
		}
		next = new(collections.Range[votingKey]).
			StartExclusive(collections.Join4(address, source, validator, uint64(math.MaxUint64))).EndExclusive(end)
		if validator == address {
			continue
		}
		row, found, err := k.checkpointAt(ctx, address, types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATION, validator, height)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		validatorRow, found, err := k.checkpointAt(ctx, validator, types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATED_TO_VALIDATOR, "", height)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		power, err := delegatorVotingPower(row.Shares, validatorRow)
		if err != nil {
			return nil, err
		}
		if power > 0 {
			powers = append(powers, DelegationPower{Validator: validator, Power: power})
		}
	}
}

func (k Keeper) firstCheckpointValidator(ctx context.Context, ranger collections.Ranger[votingKey]) (string, bool, error) {
	rows, err := k.VotingCheckpoints.Iterate(ctx, ranger)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	if !rows.Valid() {
		return "", false, nil
	}
	key, err := rows.Key()
	return key.K3(), err == nil, err
}

// CheckVotingPower compares the newest checkpoints with the stakes of this
// module. It reads every stake, so it is for tests and diagnostics. GPU bonds
// are in x/hub and are not compared.
func (k Keeper) CheckVotingPower(ctx context.Context) error {
	latest, _, err := k.latestCheckpoints(ctx)
	if err != nil {
		return err
	}
	recorded := 0
	for _, row := range latest {
		if row.Source != types.VotingPowerSource_VOTING_POWER_SOURCE_GPU && !emptyVotingRow(row) {
			recorded++
		}
	}
	compare := func(address string, source types.VotingPowerSource, validator string, power shared.Amount, shares string) error {
		want := types.VotingCheckpoint{Source: source, ValidatorAddress: validator, Power: power, Shares: shares}
		if want.Shares, err = checkVotingRow(want); err != nil {
			return err
		}
		if emptyVotingRow(want) {
			return nil // a row left behind shows in the count
		}
		recorded--
		row, _, err := k.checkpointAt(ctx, address, source, validator, math.MaxUint64)
		if err != nil {
			return err
		}
		if row.Power != want.Power || row.Shares != want.Shares {
			return types.ErrVotingBook.Wrapf("%s of %s %s: recorded %q power and %q shares, staked %q and %q",
				source, address, validator, row.Power.AtomicUnits, row.Shares, want.Power.AtomicUnits, want.Shares)
		}
		return nil
	}
	if err := k.ChannelStakes.Walk(ctx, nil, func(address string, stake types.ChannelStake) (bool, error) {
		return false, compare(address, types.VotingPowerSource_VOTING_POWER_SOURCE_CHANNEL, "", stake.Real, "")
	}); err != nil {
		return err
	}
	if err := k.GatewayStakes.Walk(ctx, nil, func(address string, stake types.GatewayStake) (bool, error) {
		return false, compare(address, types.VotingPowerSource_VOTING_POWER_SOURCE_GATEWAY, "", stake.Real, "")
	}); err != nil {
		return err
	}
	if err := k.ValidatorStakes.Walk(ctx, nil, func(address string, stake types.ValidatorStake) (bool, error) {
		return false, errors.Join(
			compare(address, types.VotingPowerSource_VOTING_POWER_SOURCE_VALIDATOR_SELF, "", stake.SelfReal, ""),
			compare(address, types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATED_TO_VALIDATOR, "", stake.DelegatedTotal, stake.TotalShares))
	}); err != nil {
		return err
	}
	if err := k.Delegations.Walk(ctx, nil, func(_ collections.Pair[string, string], d types.Delegation) (bool, error) {
		return false, compare(d.DelegatorAddress, types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATION, d.ValidatorAddress, shared.NewAmount(0), d.Shares)
	}); err != nil {
		return err
	}
	if recorded != 0 {
		return types.ErrVotingBook.Wrapf("%d checkpoints have no stake", recorded)
	}
	return nil
}
