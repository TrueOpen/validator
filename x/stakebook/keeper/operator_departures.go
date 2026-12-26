package keeper

import (
	"context"
	"math"

	"cosmossdk.io/collections"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// The size of a slash depends on what delegators moved away after the fault, and
// must be known at once. Anybody can add rows to that for the price of a
// transaction, so the slash does not add them up. DepartureSums keeps their sums
// over time spans of 1, 64, 64^2 and 64^3 seconds: any stretch of time is a few
// hundred spans at most, whatever the number of rows.
//
// The spans are kept apart by the length of the unbonding, because an entry is
// matured, and out of reach, that long after its start. Governance rarely changes
// that length, so there is one, or a few after a change.

// departureSumKey is a validator, an unbonding length, a level and a span.
type departureSumKey = collections.Quad[string, uint64, uint32, uint64]

const (
	departureSpanBits = 6
	departureLevels   = uint32(4)
)

// setDeparture writes one row and its sums.
func (s OperatorStore) setDeparture(ctx context.Context, entry types.RedelegationEntry) error {
	if err := s.removeDeparture(ctx, departureKeyOf(entry)); err != nil {
		return err
	}
	amount, err := shared.ParseAmount(entry.Amount)
	if err != nil {
		return err
	}
	if err := s.changeDepartureSums(ctx, entry, func(sum uint64) (uint64, error) { return sumUnits(sum, amount) }); err != nil {
		return err
	}
	return s.Departures.Set(ctx, departureKeyOf(entry), entry)
}

func (s OperatorStore) removeDeparture(ctx context.Context, key departureKey) error {
	entry, err := s.Departures.Get(ctx, key)
	if unreadable(err) {
		// The sums keep an unreadable row. That can only enlarge a slash by its
		// part, and must not lock the money of its owner.
		return s.Departures.Remove(ctx, key)
	}
	if err != nil {
		return err
	}
	amount, err := shared.ParseAmount(entry.Amount)
	if err != nil {
		return err
	}
	if err := s.changeDepartureSums(ctx, entry, func(sum uint64) (uint64, error) { return sum - min(sum, amount), nil }); err != nil {
		return err
	}
	return s.Departures.Remove(ctx, key)
}

func (s OperatorStore) changeDepartureSums(ctx context.Context, entry types.RedelegationEntry, change func(sum uint64) (uint64, error)) error {
	if entry.MatureTime < entry.StartTime {
		return types.ErrOperatorBook.Wrapf("entry %d matures before it starts", entry.Id)
	}
	for level := uint32(0); level < departureLevels; level++ {
		key := collections.Join4(entry.SourceValidatorAddress, entry.MatureTime-entry.StartTime, level, entry.StartTime>>(departureSpanBits*level))
		sum, err := s.DepartureSums.Get(ctx, key)
		if err != nil && !unreadable(err) {
			return err
		}
		if sum, err = change(sum); err != nil {
			return err
		}
		if sum == 0 {
			err = s.DepartureSums.Remove(ctx, key)
		} else {
			err = s.DepartureSums.Set(ctx, key, sum)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// departedSince sums what delegators moved away from the validator after a time
// and has not matured.
func (s OperatorStore) departedSince(ctx context.Context, validator string, after, now uint64) (uint64, error) {
	total, length := uint64(0), uint64(0)
	for {
		found, err := s.nextDepartureLength(ctx, validator, length)
		if err != nil || found == nil {
			return total, err
		}
		length = *found
		since := after
		if now >= length {
			since = max(since, now-length) // what started then or before has matured
		}
		if since < math.MaxUint64 {
			sum, err := s.sumDeparturesFrom(ctx, validator, length, since+1)
			if err != nil {
				return 0, err
			}
			if total, err = sumUnits(total, sum); err != nil {
				return 0, err
			}
		}
		if length == math.MaxUint64 {
			return total, nil
		}
		length++
	}
}

// nextDepartureLength returns the shortest unbonding length on record that is not
// below least.
func (s OperatorStore) nextDepartureLength(ctx context.Context, validator string, least uint64) (*uint64, error) {
	iter, err := s.DepartureSums.Iterate(ctx, new(collections.Range[departureSumKey]).
		StartInclusive(collections.Join4(validator, least, uint32(0), uint64(0))))
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	if !iter.Valid() {
		return nil, nil
	}
	key, err := iter.Key()
	if err != nil || key.K1() != validator {
		return nil, err
	}
	length := key.K2()
	return &length, nil
}

// sumDeparturesFrom adds up the spans from a second on: single seconds up to the
// next span of 64, those up to the next span of 64^2, and so on. The widest spans
// are read to the end; one is three days long.
func (s OperatorStore) sumDeparturesFrom(ctx context.Context, validator string, length, second uint64) (uint64, error) {
	total, span := uint64(0), second
	for level := uint32(0); level < departureLevels; level++ {
		end := uint64(math.MaxUint64)
		if level < departureLevels-1 {
			end = (span + 1<<departureSpanBits - 1) >> departureSpanBits << departureSpanBits
			if end == span {
				span >>= departureSpanBits
				continue
			}
		}
		iter, err := s.DepartureSums.Iterate(ctx, new(collections.Range[departureSumKey]).
			StartInclusive(collections.Join4(validator, length, level, span)).
			EndExclusive(collections.Join4(validator, length, level, end)))
		if err != nil {
			return 0, err
		}
		sums, err := iter.Values()
		if err != nil {
			return 0, err
		}
		if total, err = sumUnits(append(sums, total)...); err != nil {
			return 0, err
		}
		span = end >> departureSpanBits
	}
	return total, nil
}
