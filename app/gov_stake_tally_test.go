package app

import (
	"testing"
	"time"

	"cosmossdk.io/collections"
	"cosmossdk.io/log"
	"cosmossdk.io/math"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	abci "github.com/cometbft/cometbft/abci/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	consensustypes "github.com/cosmos/cosmos-sdk/x/consensus/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"

	emissiontypes "github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebookkeeper "github.com/TrueOpen/node/x/stakebook/keeper"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

func TestVoteTier(t *testing.T) {
	queue := func(messages ...sdk.Msg) sdk.Msg {
		return &timelocktypes.MsgQueueTimelocked{Messages: mustPack(t, messages...)}
	}
	legacy := func(content govv1beta1.Content) sdk.Msg {
		msg, err := govv1.NewLegacyContent(content, "")
		require.NoError(t, err)
		return msg
	}
	routine, high := stakebooktypes.VoteTier_VOTE_TIER_ROUTINE, stakebooktypes.VoteTier_VOTE_TIER_HIGH
	for name, tc := range map[string]struct {
		messages []sdk.Msg
		want     stakebooktypes.VoteTier
	}{
		"text":                         {nil, routine},
		"model status":                 {[]sdk.Msg{&hubtypes.MsgSetModelStatus{}}, routine},
		"bank switch":                  {[]sdk.Msg{&banktypes.MsgSetSendEnabled{}}, high},
		"bank rules":                   {[]sdk.Msg{&banktypes.MsgUpdateParams{}}, high},
		"account rules":                {[]sdk.Msg{queue(&authtypes.MsgUpdateParams{})}, high},
		"block limits":                 {[]sdk.Msg{queue(&consensustypes.MsgUpdateParams{})}, high},
		"treasury payment":             {[]sdk.Msg{queue(&hubtypes.MsgTreasurySpend{})}, routine},
		"treasury payment and vault":   {[]sdk.Msg{queue(&hubtypes.MsgTreasurySpend{}, &emissiontypes.MsgSpendOverflowVault{})}, high},
		"rules in the queue":           {[]sdk.Msg{queue(&stakebooktypes.MsgUpdateStakebookParams{})}, high},
		"upgrade in the queue":         {[]sdk.Msg{&hubtypes.MsgSetModelStatus{}, queue(&upgradetypes.MsgSoftwareUpgrade{})}, high},
		"rules that are not queued":    {[]sdk.Msg{&hubtypes.MsgUpdateHubParams{}}, high},
		"punishment of the validators": {[]sdk.Msg{queue(&slashingtypes.MsgUpdateParams{})}, high},
		"a new validator":              {[]sdk.Msg{legacy(&hubtypes.MintBondV1{})}, high},
		"a validator less":             {[]sdk.Msg{legacy(&hubtypes.BurnBondV1{})}, high},
		"legacy text":                  {[]sdk.Msg{legacy(govv1beta1.NewTextProposal("t", "d"))}, routine},
	} {
		require.Equal(t, tc.want, voteTier(mustPack(t, tc.messages...)), name)
	}
	unread := &codectypes.Any{TypeUrl: sdk.MsgTypeURL(&hubtypes.MsgSetModelStatus{})}
	require.Equal(t, high, voteTier([]*codectypes.Any{unread}), "what cannot be read is not routine")
}

func TestStakeResultsInBondedTokens(t *testing.T) {
	total, results := stakeResults(stakebookkeeper.StakeTally{Yes: 300, Abstain: 50, No: 40, Veto: 10, Total: 1_000, Passes: true}, math.NewInt(7_000))
	require.Equal(t, "2800.000000000000000000", total.String())
	require.Equal(t, "2100", results[govv1.OptionYes].TruncateInt().String())
	require.Equal(t, "350", results[govv1.OptionAbstain].TruncateInt().String())
	require.Equal(t, "280", results[govv1.OptionNo].TruncateInt().String())
	require.Equal(t, "70", results[govv1.OptionNoWithVeto].TruncateInt().String())
	total, _ = stakeResults(stakebookkeeper.StakeTally{Yes: 300, Abstain: 50, Total: 1_000}, math.NewInt(7_000))
	require.Equal(t, "350.000000000000000000", total.String(), "only what abstained, so x/gov rejects")
	total, _ = stakeResults(stakebookkeeper.StakeTally{}, math.NewInt(7_000))
	require.True(t, total.IsZero())
}

// The whole way on a chain: validators vote equally until 210 million TO1 were staked
// for 14 days,
// a proposal from before that keeps the old count, later ones follow the stake.
func TestProposalsFollowTheStakeAfterTheSwitch(t *testing.T) {
	const to1 = emissiontypes.UTO1PerTO1
	app, ctx, operator, _ := doubleSignChain(t)
	// The day the fixture opens by hand has no parameters, which no genesis takes.
	require.NoError(t, app.EmissionKeeper.DayRecords.Remove(ctx, 20_600))
	chain := &timelockChain{t: t, app: app, now: ctx.BlockTime()}
	owner := testAccount(1)
	authority := app.GovKeeper.GetAuthority()
	delegations, err := app.StakingKeeper.GetAllDelegations(ctx)
	require.NoError(t, err)
	require.Len(t, delegations, 1)
	bonded := sdk.MustAccAddressFromBech32(delegations[0].DelegatorAddress)
	require.NotEqual(t, owner, bonded)

	deliver := func(app *App, ctx sdk.Context, msg sdk.Msg) error {
		cached, write := ctx.CacheContext()
		_, err := app.MsgServiceRouter().Handler(msg)(cached, msg)
		if err == nil {
			write()
		}
		return err
	}
	send := func(msg sdk.Msg) error { t.Helper(); return deliver(app, chain.context(), msg) }
	deposit := func(from sdk.AccAddress, role stakebooktypes.StakeRole, amount uint64) {
		t.Helper()
		require.NoError(t, send(&stakebooktypes.MsgDepositRealStake{DepositorAddress: from.String(), Role: role, Amount: shared.NewAmount(amount)}))
	}
	params, err := app.GovKeeper.Params.Get(ctx)
	require.NoError(t, err)
	params.Quorum = "0.15" // as on a mainnet; the 0.334 of the SDK would apply on top
	params.MinDeposit = sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 100))
	params.ExpeditedMinDeposit = sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 200))
	require.NoError(t, app.GovKeeper.Params.Set(ctx, params))
	propose := func(denom string, expedited bool) (uint64, error) {
		t.Helper()
		id, err := app.GovKeeper.ProposalID.Peek(chain.context())
		require.NoError(t, err)
		msg := &govv1.MsgSubmitProposal{
			Messages:       mustPack(t, banktypes.NewMsgSetSendEnabled(authority, []*banktypes.SendEnabled{{Denom: denom, Enabled: false}}, nil)),
			InitialDeposit: sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 200)), Proposer: owner.String(), Title: denom, Summary: denom, Expedited: expedited,
		}
		return id, send(msg)
	}
	vote := func(id uint64, voter sdk.AccAddress, option govv1.VoteOption) error {
		return send(&govv1.MsgVote{ProposalId: id, Voter: voter.String(), Option: option})
	}
	active := func() bool {
		t.Helper()
		yes, err := app.StakebookKeeper.StakeVotingActive.Get(chain.context())
		require.NoError(t, err)
		return yes
	}

	require.NoError(t, send(banktypes.NewMsgSend(owner, operator, sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 150_000_000*int64(to1))))))
	deposit(operator, stakebooktypes.StakeRole_STAKE_ROLE_VALIDATOR, 150_000_000*to1)
	deposit(owner, stakebooktypes.StakeRole_STAKE_ROLE_CHANNEL, 60_000_000*to1-22) // the genesis has 21
	chain.block(time.Second)
	chain.block(14 * 24 * time.Hour)
	require.False(t, active(), "one short of the total")
	deposit(owner, stakebooktypes.StakeRole_STAKE_ROLE_CHANNEL, 1)
	chain.block(time.Second)
	chain.block(13 * 24 * time.Hour)
	old, err := propose("old", false)
	require.NoError(t, err)
	require.Zero(t, countEvents(chain.block(24*time.Hour-time.Second), "stakebook.v1.EventStakeVotingActivated"))
	require.False(t, active())
	require.Equal(t, 1, countEvents(chain.block(time.Second), "stakebook.v1.EventStakeVotingActivated"))
	require.True(t, active())

	_, err = propose("fast", true)
	require.ErrorIs(t, err, stakebooktypes.ErrProposalSnapshot)
	yes, err := propose("yes", false)
	require.NoError(t, err)
	no, err := propose("no", false)
	require.NoError(t, err)
	quiet, err := propose("quiet", false)
	require.NoError(t, err)

	// The ubond decide the old proposal and nothing else.
	require.NoError(t, vote(old, bonded, govv1.OptionYes))
	require.NoError(t, vote(old, owner, govv1.OptionNoWithVeto))
	for _, id := range []uint64{yes, no, quiet} {
		require.ErrorIs(t, vote(id, bonded, govv1.OptionYes), stakebooktypes.ErrVotePowerTooLow)
	}
	require.NoError(t, vote(yes, operator, govv1.OptionYes))
	require.NoError(t, vote(yes, owner, govv1.OptionNo))
	require.NoError(t, vote(no, operator, govv1.OptionNo))
	require.NoError(t, vote(no, owner, govv1.OptionYes))
	chain.block(time.Second)

	tally := func(app *App, ctx sdk.Context, id uint64) (bool, govv1.TallyResult) {
		t.Helper()
		proposal, err := app.GovKeeper.Proposals.Get(ctx, id)
		require.NoError(t, err)
		passes, burn, result, err := app.GovKeeper.Tally(ctx, proposal)
		require.NoError(t, err)
		require.False(t, burn)
		return passes, result
	}
	// Jailing the validator takes its votes out and turns both results round.
	jailed, _ := chain.context().CacheContext()
	validator, err := app.StakingKeeper.GetValidator(jailed, sdk.ValAddress(operator))
	require.NoError(t, err)
	validator.Jailed = true
	require.NoError(t, app.StakingKeeper.SetValidator(jailed, validator))
	for id, want := range map[uint64]bool{yes: false, no: true} {
		passes, _ := tally(app, jailed, id)
		require.Equal(t, want, passes)
	}
	validator.Jailed, validator.Status = false, stakingtypes.Unbonding
	require.NoError(t, app.StakingKeeper.SetValidator(jailed, validator))
	passed, _ := tally(app, jailed, no)
	require.True(t, passed, "a validator that left does not count either")

	// Much of the stake leaves. It stays stake voting, and the snapshot counts, but the
	// only validator has to agree as well.
	require.NoError(t, send(&stakebooktypes.MsgRequestUnbond{OwnerAddress: owner.String(), Role: stakebooktypes.StakeRole_STAKE_ROLE_CHANNEL, Amount: shared.NewAmount(60_000_000*to1 - 21)}))
	chain.block(time.Second)
	require.True(t, active())

	// An export knows the votes: a changed vote replaces the old one.
	exported, err := app.ExportAppStateAndValidators(false, nil, nil)
	require.NoError(t, err)
	db := dbm.NewMemDB()
	t.Cleanup(func() { _ = db.Close() })
	copied := &timelockChain{t: t, now: chain.now, app: New(log.NewNopLogger(), db, nil, true, smokeAppOptions(), baseapp.SetChainID(SimAppChainID))}
	_, err = copied.app.InitChain(&abci.RequestInitChain{
		ChainId: SimAppChainID, Validators: []abci.ValidatorUpdate{}, InitialHeight: exported.Height, Time: chain.now,
		ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: exported.AppState,
	})
	require.NoError(t, err)
	_, err = copied.app.FinalizeBlock(&abci.RequestFinalizeBlock{Height: exported.Height, Time: copied.now, Hash: testFinalizeBlockHash(exported.Height)})
	require.NoError(t, err)
	_, err = copied.app.Commit()
	require.NoError(t, err)
	var results []govv1.TallyResult
	for _, chain := range []*timelockChain{chain, copied} {
		ctx, _ := chain.context().CacheContext()
		require.NoError(t, deliver(chain.app, ctx, &govv1.MsgVote{ProposalId: no, Voter: operator.String(), Option: govv1.OptionYes}))
		passes, result := tally(chain.app, ctx, no)
		require.True(t, passes)
		require.Equal(t, "0", result.NoCount)
		results = append(results, result)
	}
	require.Equal(t, results[0], results[1])

	chain.block(*params.VotingPeriod)
	for id, want := range map[uint64]govv1.ProposalStatus{
		old: govv1.StatusPassed, yes: govv1.StatusPassed, no: govv1.StatusRejected, quiet: govv1.StatusRejected,
	} {
		proposal, err := app.GovKeeper.Proposals.Get(chain.context(), id)
		require.NoError(t, err)
		require.Equal(t, want, proposal.Status, "%s: %s", proposal.Title, proposal.FailedReason)
	}
	for range 3 { // one proposal is cleared per block
		chain.block(time.Second)
	}
	left := 0
	require.NoError(t, app.GovKeeper.Votes.Walk(chain.context(), nil, func(collections.Pair[uint64, sdk.AccAddress], govv1.Vote) (bool, error) {
		left++
		return false, nil
	}))
	require.Zero(t, left)
}

// After the switch, with next to nothing staked, three validators without any TO1 decide
// together what little stake cannot decide alone.
func TestValidatorsWithoutStakeStillVoteAfterTheSwitch(t *testing.T) {
	app, ctx, _, _ := doubleSignChain(t)
	first, err := app.StakingKeeper.GetValidator(ctx, sdk.ValAddress(testAccount(8)))
	require.NoError(t, err)
	voters := []sdk.AccAddress{testAccount(8), testAccount(0x62), testAccount(0x63)}
	for _, voter := range voters[1:] {
		copied := first
		copied.OperatorAddress = sdk.ValAddress(voter).String()
		require.NoError(t, app.StakingKeeper.SetValidator(ctx, copied))
		require.NoError(t, app.StakingKeeper.SetValidatorByPowerIndex(ctx, copied))
	}
	require.NoError(t, app.StakebookKeeper.StakeVotingActive.Set(ctx, true))
	rules, err := app.GovKeeper.Params.Get(ctx)
	require.NoError(t, err)
	rules.Quorum = "0.15"
	require.NoError(t, app.GovKeeper.Params.Set(ctx, rules))
	passes := func(stakeLeaves bool, options ...govv1.VoteOption) bool {
		t.Helper()
		ctx, _ := ctx.CacheContext()
		proposal, err := app.GovKeeper.SubmitProposal(ctx, []sdk.Msg{banktypes.NewMsgSetSendEnabled(app.GovKeeper.GetAuthority(), nil, nil)}, "", "t", "t", voters[0], false)
		require.NoError(t, err)
		require.NoError(t, app.GovKeeper.ActivateVotingPeriod(ctx, proposal))
		for i, option := range options {
			if option != govv1.OptionEmpty {
				require.NoError(t, app.GovKeeper.AddVote(ctx, proposal.Id, voters[i], govv1.NewNonSplitVoteOption(option), ""))
			}
		}
		if stakeLeaves {
			require.NoError(t, app.StakebookKeeper.VotingTotalCheckpoints.Clear(ctx, nil))
		}
		proposal, err = app.GovKeeper.Proposals.Get(ctx, proposal.Id)
		require.NoError(t, err)
		passes, burn, _, err := app.GovKeeper.Tally(ctx, proposal)
		require.NoError(t, err)
		require.False(t, burn)
		return passes
	}
	// The first of them holds 14 of the 21 utoken there are.
	const none, yes, no = govv1.OptionEmpty, govv1.OptionYes, govv1.OptionNo
	require.True(t, passes(false, yes, yes))
	require.False(t, passes(false, yes), "enough stake, one of three validators")
	require.False(t, passes(false, yes, no, no))
	require.False(t, passes(false, none, yes, yes), "enough validators, no stake voted")
	require.False(t, passes(false, no, yes, yes), "the stake says no")
	require.True(t, passes(true, no, yes, yes), "there is no stake")
	require.False(t, passes(true, yes, no))
}

// Three validators with one vote each. More than half of them have to say yes when the
// rule is on; one is enough for x/gov when it is off.
func TestMostValidatorsHaveToSayYesBeforeTheSwitch(t *testing.T) {
	app, ctx, _, _ := doubleSignChain(t)
	delegations, err := app.StakingKeeper.GetAllDelegations(ctx)
	require.NoError(t, err)
	require.Len(t, delegations, 1)
	first, err := app.StakingKeeper.GetValidator(ctx, sdk.ValAddress(testAccount(8)))
	require.NoError(t, err)
	// The others are copies of the validator of the genesis.
	voters := []sdk.AccAddress{sdk.MustAccAddressFromBech32(delegations[0].DelegatorAddress), testAccount(0x62), testAccount(0x63)}
	last := first
	for _, voter := range voters[1:] {
		last.OperatorAddress = sdk.ValAddress(voter).String()
		require.NoError(t, app.StakingKeeper.SetValidator(ctx, last))
		require.NoError(t, app.StakingKeeper.SetValidatorByPowerIndex(ctx, last))
		require.NoError(t, app.StakingKeeper.SetDelegation(ctx, stakingtypes.NewDelegation(voter.String(), last.OperatorAddress, last.DelegatorShares)))
	}
	params, err := app.StakebookKeeper.Params.Get(ctx)
	require.NoError(t, err)
	passes := func(ctx sdk.Context, majority bool, options ...govv1.VoteOption) bool {
		t.Helper()
		ctx, _ = ctx.CacheContext()
		params.ValidatorVotesNeedMajority = majority
		require.NoError(t, app.StakebookKeeper.Params.Set(ctx, params))
		proposal, err := app.GovKeeper.SubmitProposal(ctx, []sdk.Msg{banktypes.NewMsgSetSendEnabled(app.GovKeeper.GetAuthority(), nil, nil)}, "", "t", "t", voters[0], false)
		require.NoError(t, err)
		require.NoError(t, app.GovKeeper.ActivateVotingPeriod(ctx, proposal))
		for i, option := range options {
			require.NoError(t, app.GovKeeper.AddVote(ctx, proposal.Id, voters[i], govv1.NewNonSplitVoteOption(option), ""))
		}
		proposal, err = app.GovKeeper.Proposals.Get(ctx, proposal.Id)
		require.NoError(t, err)
		passes, burn, _, err := app.GovKeeper.Tally(ctx, proposal)
		require.NoError(t, err)
		require.False(t, burn)
		return passes
	}
	const yes, abstain, no = govv1.OptionYes, govv1.OptionAbstain, govv1.OptionNo
	require.True(t, passes(ctx, false, yes), "one of three, as x/gov has it")
	require.False(t, passes(ctx, true, yes))
	require.False(t, passes(ctx, true, yes, abstain, abstain), "abstaining is no approval")
	require.True(t, passes(ctx, true, yes, yes))
	require.True(t, passes(ctx, true, yes, yes, no))
	require.False(t, passes(ctx, true, no, no, yes))
	require.False(t, passes(ctx, true))

	// Two are left when one is jailed. One of two is not more than half.
	require.NoError(t, app.StakingKeeper.DeleteValidatorByPowerIndex(ctx, last))
	require.False(t, passes(ctx, true, yes))
	require.False(t, passes(ctx, true, yes, no, yes), "the third is jailed")
	require.True(t, passes(ctx, true, yes, yes))
}

// The 14 days are counted by the time of the blocks. A software upgrade does not start
// them again, and the time the chain stands still for it counts.
func TestAnUpgradeKeepsTheCountToStakeVoting(t *testing.T) {
	const day = 24 * time.Hour
	app, ctx, _, _ := doubleSignChain(t)
	require.NoError(t, app.EmissionKeeper.DayRecords.Remove(ctx, 20_600))
	chain := &timelockChain{t: t, app: app, now: ctx.BlockTime()}
	params, err := app.StakebookKeeper.Params.Get(ctx)
	require.NoError(t, err)
	params.StakeVotingActivationTotal = shared.NewAmount(21) // what the genesis has
	require.NoError(t, app.StakebookKeeper.Params.Set(ctx, params))
	chain.block(time.Second)
	since, err := app.StakebookKeeper.StakeVotingSinceTime.Get(chain.context())
	require.NoError(t, err)
	require.Equal(t, uint64(chain.now.Unix()), since)

	chain.block(5 * day)
	height := app.LastBlockHeight() + 1
	require.NoError(t, app.UpgradeKeeper.ScheduleUpgrade(chain.context(), upgradetypes.Plan{Name: "later", Height: height}))
	app.UpgradeKeeper.SetUpgradeHandler("later", app.upgradeHandler(upgrade{name: "later"}))
	chain.block(3 * day) // no block for three days
	done, err := app.UpgradeKeeper.GetDoneHeight(chain.context(), "later")
	require.NoError(t, err)
	require.Equal(t, height, done)
	kept, err := app.StakebookKeeper.StakeVotingSinceTime.Get(chain.context())
	require.NoError(t, err)
	require.Equal(t, since, kept)
	require.Zero(t, countEvents(chain.block(6*day-time.Second), "stakebook.v1.EventStakeVotingActivated"))
	require.Equal(t, 1, countEvents(chain.block(time.Second), "stakebook.v1.EventStakeVotingActivated"))
}
