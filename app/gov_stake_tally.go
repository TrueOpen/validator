package app

// Counting proposals by real stake.
//
// Until the real stake on this chain has been at
// StakebookParamsV1.stake_voting_activation_total, 210 million TO1, for 14 days without
// a break, x/gov counts `ubond` as it always did: every validator holds the same amount, so every validator
// has one vote. From then on a proposal is decided by the TO1 its voters had staked in
// the block before it was made. Basis: item 11 of the owner's decisions of
// 2026-12-27. The switch happens by itself, once, and is never undone; x/stakebook
// stores it. A proposal made before the switch is still counted the old way.
//
// Until the switch, StakebookParamsV1.validator_votes_need_majority can ask for the
// votes of more than half of all validators. It has nothing to do with the switch: off,
// a proposal needs only what x/gov asks for.
//
// After the switch, while less than those 210 million are staked, a proposal needs both
// the stake and a yes from more than half of the validators.
//
// x/stakebook keeps the running tally. x/gov calls stakeTally at the end of the
// voting period, and still applies its own quorum, veto and threshold afterwards.

import (
	"context"
	"maps"
	"slices"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govkeeper "github.com/cosmos/cosmos-sdk/x/gov/keeper"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	stakebookkeeper "github.com/TrueOpen/node/x/stakebook/keeper"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// highTierMsgTypeURLs are the messages beside the timelocked ones that touch every
// account.
var highTierMsgTypeURLs = map[string]bool{
	"/cosmos.bank.v1beta1.MsgUpdateParams":   true,
	"/cosmos.bank.v1beta1.MsgSetSendEnabled": true,
}

// voteTier is the pass rule of a proposal with these messages. One message of the
// high tier is enough. Paying from the treasury has its own limits and is routine.
func voteTier(messages []*codectypes.Any) stakebooktypes.VoteTier {
	for _, packed := range messages {
		if packed == nil || highTier(packed) {
			return stakebooktypes.VoteTier_VOTE_TIER_HIGH
		}
	}
	return stakebooktypes.VoteTier_VOTE_TIER_ROUTINE
}

func highTier(packed *codectypes.Any) bool {
	if packed.TypeUrl == sdk.MsgTypeURL(&hubtypes.MsgTreasurySpend{}) {
		return false
	}
	if timelockedMsgTypeURLs[packed.TypeUrl] || highTierMsgTypeURLs[packed.TypeUrl] {
		return true
	}
	switch msg := packed.GetCachedValue().(type) {
	case nil:
		return true // what cannot be read is not routine
	case *timelocktypes.MsgQueueTimelocked:
		return voteTier(msg.Messages) == stakebooktypes.VoteTier_VOTE_TIER_HIGH
	case *govv1.MsgExecLegacyContent:
		content, err := govv1.LegacyContentFromMessage(msg)
		if err != nil {
			return true
		}
		switch content.(type) {
		case *hubtypes.MintBondV1, *hubtypes.BurnBondV1, *hubtypes.ReplaceBuilderSetV1:
			return true
		}
	}
	return false
}

// govProposals gives x/stakebook what it needs of x/gov.
type govProposals struct{ gov *govkeeper.Keeper }

var _ stakebookkeeper.ProposalSource = govProposals{}

func (p govProposals) Proposal(ctx context.Context, proposalID uint64) (stakebookkeeper.ProposalView, error) {
	proposal, err := p.gov.Proposals.Get(ctx, proposalID)
	if err != nil {
		return stakebookkeeper.ProposalView{}, err
	}
	return stakebookkeeper.ProposalView{
		Tier: voteTier(proposal.Messages), Voting: proposal.Status == govv1.StatusVotingPeriod, Expedited: proposal.Expedited,
	}, nil
}

func (p govProposals) Vote(ctx context.Context, proposalID uint64, voter sdk.AccAddress) (govv1.Vote, error) {
	return p.gov.Votes.Get(ctx, collections.Join(proposalID, voter))
}

func (p govProposals) RemoveVote(ctx context.Context, proposalID uint64, voter sdk.AccAddress) error {
	return p.gov.Votes.Remove(ctx, collections.Join(proposalID, voter))
}

// installStakeTally puts the switch in front of the tally of x/gov. The copy keeps the
// SDK's own function, which this chain cannot name but can still call through Tally.
func (app *App) installStakeTally() {
	equalVotes := *app.GovKeeper
	govkeeper.WithCustomCalculateVoteResultsAndVotingPowerFn(func(
		ctx context.Context, _ govkeeper.Keeper, proposal govv1.Proposal, validators map[string]govv1.ValidatorGovInfo,
	) (math.LegacyDec, map[govv1.VoteOption]math.LegacyDec, error) {
		operators, err := validatorAccounts(validators)
		if err != nil {
			return math.LegacyDec{}, nil, err
		}
		tally, active, err := app.StakebookKeeper.StakeTally(ctx, proposal.Id, operators)
		if !active {
			if err != nil {
				return math.LegacyDec{}, nil, err
			}
			total, results, err := defaultTally(ctx, equalVotes, proposal)
			if err != nil {
				return total, results, err
			}
			needed, err := app.StakebookKeeper.NeedsValidatorMajority(ctx, proposal.Id)
			if needed && !overHalf(results[govv1.OptionYes], validators) {
				total = results[govv1.OptionAbstain] // x/gov always rejects this
			}
			return total, results, err
		}
		if err != nil {
			// An error here would stop the chain. A proposal nobody can count fails.
			sdk.UnwrapSDKContext(ctx).Logger().Error("cannot count the stake of a proposal", "proposal", proposal.Id, "error", err)
			return math.LegacyZeroDec(), voteResults([4]math.LegacyDec{math.LegacyZeroDec(), math.LegacyZeroDec(), math.LegacyZeroDec(), math.LegacyZeroDec()}), nil
		}
		bonded, err := app.StakingKeeper.TotalBondedTokens(ctx)
		if err != nil {
			return math.LegacyDec{}, nil, err
		}
		total, results := stakeResults(tally, bonded)
		return total, results, nil
	})(app.GovKeeper)
}

// overHalf reports whether yes is more than half of what all validators that can vote
// at this moment hold together, also those that did not vote. They hold the same
// amount each, so this is more than half of the validators. A quorum of 15% alone
// would let two of ten decide while the others are away.
func overHalf(yes math.LegacyDec, validators map[string]govv1.ValidatorGovInfo) bool {
	all := math.ZeroInt()
	for _, validator := range validators {
		all = all.Add(validator.BondedTokens)
	}
	return yes.MulInt64(2).GT(math.LegacyNewDecFromInt(all))
}

// validatorAccounts are the accounts of the validators x/gov counts: all bonded ones
// that are not jailed. The map is walked in order, so that every node reads alike.
func validatorAccounts(validators map[string]govv1.ValidatorGovInfo) ([]sdk.AccAddress, error) {
	accounts := make([]sdk.AccAddress, 0, len(validators))
	for _, operator := range slices.Sorted(maps.Keys(validators)) {
		address, err := sdk.ValAddressFromBech32(operator)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, sdk.AccAddress(address))
	}
	return accounts, nil
}

// defaultTally is the count of the SDK. x/gov's result has whole ubond, so a vote
// that was split between options can lose less than one of them per option.
func defaultTally(ctx context.Context, gov govkeeper.Keeper, proposal govv1.Proposal) (math.LegacyDec, map[govv1.VoteOption]math.LegacyDec, error) {
	_, _, counted, err := gov.Tally(ctx, proposal)
	if err != nil {
		return math.LegacyDec{}, nil, err
	}
	var parts [4]math.LegacyDec
	total := math.LegacyZeroDec()
	for i, count := range []string{counted.YesCount, counted.AbstainCount, counted.NoCount, counted.NoWithVetoCount} {
		if parts[i], err = math.LegacyNewDecFromStr(count); err != nil {
			return math.LegacyDec{}, nil, err
		}
		total = total.Add(parts[i])
	}
	return total, voteResults(parts), nil
}

// stakeResults states a stake tally in ubond, because x/gov divides by all bonded
// ubond: a tenth of the stake becomes a tenth of the ubond. The TO1 behind it are in
// QueryProposalTier. x/gov does not know the pass rule of the tier, so for a proposal
// that misses it the total is only what abstained, which x/gov always rejects.
func stakeResults(tally stakebookkeeper.StakeTally, bonded math.Int) (math.LegacyDec, map[govv1.VoteOption]math.LegacyDec) {
	scale := func(power uint64) math.LegacyDec {
		if tally.Total == 0 {
			return math.LegacyZeroDec()
		}
		return math.LegacyNewDecFromInt(bonded.Mul(math.NewIntFromUint64(power))).QuoInt(math.NewIntFromUint64(tally.Total))
	}
	parts := [4]math.LegacyDec{scale(tally.Yes), scale(tally.Abstain), scale(tally.No), scale(tally.Veto)}
	total := parts[1]
	if tally.Passes {
		total = scale(tally.Voted())
	}
	return total, voteResults(parts)
}

func voteResults(parts [4]math.LegacyDec) map[govv1.VoteOption]math.LegacyDec {
	return map[govv1.VoteOption]math.LegacyDec{
		govv1.OptionYes: parts[0], govv1.OptionAbstain: parts[1], govv1.OptionNo: parts[2], govv1.OptionNoWithVeto: parts[3],
	}
}

// restoreStakeVotes runs after a genesis import. The state of x/stakebook has the
// tallies but not who voted; x/gov has the votes. A vote on a proposal that ended was
// counted before the export and has no further use.
func (app *App) restoreStakeVotes(ctx context.Context) error {
	var votes []govv1.Vote
	if err := app.GovKeeper.Votes.Walk(ctx, nil, func(_ collections.Pair[uint64, sdk.AccAddress], vote govv1.Vote) (bool, error) {
		votes = append(votes, vote)
		return false, nil
	}); err != nil {
		return err
	}
	open := openProposals{app.GovKeeper}
	for _, vote := range votes {
		counted, err := app.StakebookKeeper.ProposalVotes.Has(ctx, vote.ProposalId)
		if err != nil {
			return err
		}
		if !counted {
			continue
		}
		voter, err := sdk.AccAddressFromBech32(vote.Voter)
		if err != nil {
			return err
		}
		voting, err := open.IsProposalOpen(ctx, vote.ProposalId)
		if err != nil {
			return err
		}
		if voting {
			err = app.StakebookKeeper.RestoreProposalVoter(ctx, vote.ProposalId, voter, vote.Options)
		} else {
			err = app.GovKeeper.Votes.Remove(ctx, collections.Join(vote.ProposalId, voter))
		}
		if err != nil {
			return err
		}
	}
	return nil
}
