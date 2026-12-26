package keeper

import (
	"math/big"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// maxVotingShareBits bounds a share amount; it leaves room for any exchange rate
// between shares and the 55-bit token supply.
const maxVotingShareBits = 256

// parseVotingShares reads a decimal share amount. Empty means none.
func parseVotingShares(shares string) (*big.Int, error) {
	if shares == "" {
		return new(big.Int), nil
	}
	if len(shares) > 80 {
		return nil, types.ErrInvalidVotingPower.Wrap("shares are too long")
	}
	value, ok := new(big.Int).SetString(shares, 10)
	if !ok || value.Sign() < 0 || value.BitLen() > maxVotingShareBits || value.String() != shares {
		return nil, types.ErrInvalidVotingPower.Wrapf("shares %q are not a canonical decimal integer", shares)
	}
	return value, nil
}

// checkVotingRow checks that a row has the fields of its source and no others,
// and returns its shares in canonical form.
func checkVotingRow(row types.VotingCheckpoint) (string, error) {
	switch row.Source {
	case types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATION:
		if row.ValidatorAddress == "" || row.Power != shared.NewAmount(0) {
			return "", types.ErrInvalidVotingPower.Wrap("a delegation names a validator and has shares, not power")
		}
	case types.VotingPowerSource_VOTING_POWER_SOURCE_DELEGATED_TO_VALIDATOR:
		if row.ValidatorAddress != "" {
			return "", types.ErrInvalidVotingPower.Wrap("only a delegation names a validator")
		}
	case types.VotingPowerSource_VOTING_POWER_SOURCE_GPU,
		types.VotingPowerSource_VOTING_POWER_SOURCE_GATEWAY,
		types.VotingPowerSource_VOTING_POWER_SOURCE_VALIDATOR_SELF,
		types.VotingPowerSource_VOTING_POWER_SOURCE_CHANNEL:
		if row.ValidatorAddress != "" || row.Shares != "" {
			return "", types.ErrInvalidVotingPower.Wrapf("%s has neither a validator nor shares", row.Source)
		}
		return "", nil
	default:
		return "", types.ErrInvalidVotingPower.Wrapf("unknown source %d", row.Source)
	}
	shares, err := parseVotingShares(row.Shares)
	if err != nil {
		return "", err
	}
	return shares.String(), nil
}

// emptyVotingRow reports whether a row reads the same as no row.
func emptyVotingRow(row types.VotingCheckpoint) bool {
	return row.Power == shared.NewAmount(0) && (row.Shares == "" || row.Shares == "0")
}

// delegatorVotingPower is floor(shares * delegated total / total shares).
func delegatorVotingPower(shares string, validatorRow types.VotingCheckpoint) (uint64, error) {
	held, err := parseVotingShares(shares)
	if err != nil {
		return 0, err
	}
	totalShares, err := parseVotingShares(validatorRow.Shares)
	if err != nil {
		return 0, err
	}
	if held.Sign() == 0 || totalShares.Sign() == 0 {
		return 0, nil
	}
	if held.Cmp(totalShares) > 0 {
		return 0, types.ErrVotingBook.Wrapf("a delegator holds %s of %s shares", held, totalShares)
	}
	power, err := shared.ParseAmount(validatorRow.Power)
	if err != nil {
		return 0, err
	}
	// Not above power, so it fits.
	return held.Mul(held, new(big.Int).SetUint64(power)).Quo(held, totalShares).Uint64(), nil
}

// votingShareBook compares the shares of one validator's delegators with its total.
type votingShareBook struct{ held, total big.Int }

func votingSharesOf(books map[string]*votingShareBook, validator string) *votingShareBook {
	if books[validator] == nil {
		books[validator] = &votingShareBook{}
	}
	return books[validator]
}

func (b *votingShareBook) covered() bool { return b.held.Cmp(&b.total) <= 0 }
