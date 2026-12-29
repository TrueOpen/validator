package app

// More than half of all validators have to agree.
//
// x/gov counts `ubond`. Every validator holds the same amount, so every validator has
// one vote. x/gov asks for a quorum and a share of the votes cast, which two of ten
// validators could reach while the others are away. On a chain with real value a
// proposal therefore also needs a yes from more than half of the validators that can
// vote. x/gov still applies its own quorum, veto and threshold afterwards.

import (
	"context"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govkeeper "github.com/cosmos/cosmos-sdk/x/gov/keeper"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	shieldtypes "github.com/TrueOpen/node/x/shield/types"
)

// installMajorityTally puts the rule behind the tally of x/gov. The copy keeps the
// SDK's own function, which this chain cannot name but can still call through Tally.
func (app *App) installMajorityTally() {
	sdkTally := *app.GovKeeper
	govkeeper.WithCustomCalculateVoteResultsAndVotingPowerFn(func(
		ctx context.Context, _ govkeeper.Keeper, proposal govv1.Proposal, validators map[string]govv1.ValidatorGovInfo,
	) (math.LegacyDec, map[govv1.VoteOption]math.LegacyDec, error) {
		total, results, err := defaultTally(ctx, sdkTally, proposal)
		if err != nil {
			return total, results, err
		}
		if shieldtypes.RequiresMainnetSafeguards(sdk.UnwrapSDKContext(ctx).ChainID()) && !overHalf(results[govv1.OptionYes], validators) {
			total = results[govv1.OptionAbstain] // x/gov always rejects this
		}
		return total, results, nil
	})(app.GovKeeper)
}

// overHalf reports whether yes is more than half of what all validators that can vote
// at this moment hold together, also those that did not vote.
func overHalf(yes math.LegacyDec, validators map[string]govv1.ValidatorGovInfo) bool {
	all := math.ZeroInt()
	for _, validator := range validators {
		all = all.Add(validator.BondedTokens)
	}
	return yes.MulInt64(2).GT(math.LegacyNewDecFromInt(all))
}

// defaultTally is the count of the SDK. x/gov's result has whole ubond, so a vote
// that was split between options can lose less than one of them per option.
func defaultTally(ctx context.Context, gov govkeeper.Keeper, proposal govv1.Proposal) (math.LegacyDec, map[govv1.VoteOption]math.LegacyDec, error) {
	_, _, counted, err := gov.Tally(ctx, proposal)
	if err != nil {
		return math.LegacyDec{}, nil, err
	}
	results := map[govv1.VoteOption]math.LegacyDec{}
	total := math.LegacyZeroDec()
	for _, vote := range []struct {
		option govv1.VoteOption
		count  string
	}{
		{govv1.OptionYes, counted.YesCount}, {govv1.OptionAbstain, counted.AbstainCount},
		{govv1.OptionNo, counted.NoCount}, {govv1.OptionNoWithVeto, counted.NoWithVetoCount},
	} {
		amount, err := math.LegacyNewDecFromStr(vote.count)
		if err != nil {
			return math.LegacyDec{}, nil, err
		}
		results[vote.option] = amount
		total = total.Add(amount)
	}
	return total, results, nil
}
