package types

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
)

func TestHeldStakeCountsEveryPlace(t *testing.T) {
	leaving := func(units uint64) []UnbondingEntry { return []UnbondingEntry{{Amount: shared.NewAmount(units)}} }
	gs := GenesisState{
		ChannelStakes: []ChannelStake{{Real: shared.NewAmount(1), Bootstrap: shared.NewAmount(1_000), Unbonding: leaving(2)}},
		GatewayStakes: []GatewayStake{{Real: shared.NewAmount(4), Bootstrap: shared.NewAmount(1_000), Unbonding: leaving(8)}},
		ValidatorStakes: []ValidatorStake{{
			SelfReal: shared.NewAmount(16), SelfBootstrap: shared.NewAmount(1_000), DelegatedTotal: shared.NewAmount(32), Unbonding: leaving(64),
		}},
		DelegationUnbondings: []DelegationUnbonding{{Entries: leaving(128)}},
		Redelegations:        []RedelegationEntry{{Amount: shared.NewAmount(1_000)}}, // already in a delegated total
	}
	held, err := gs.HeldStake()
	require.NoError(t, err)
	require.Equal(t, uint64(255), held)

	gs.ChannelStakes[0].Real = shared.NewAmount(math.MaxUint64)
	_, err = gs.HeldStake()
	require.ErrorContains(t, err, "more than uint64")
	gs.ChannelStakes[0].Real = shared.Amount{}
	_, err = gs.HeldStake()
	require.Error(t, err)
}
