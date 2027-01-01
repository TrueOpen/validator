package keeper

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/custody/types"
	issuancetypes "github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

func (f *fixture) proposeMint(member string, custody uint64) (types.CustodyProposal, error) {
	response, err := f.msg.CustodyMint(f.ctx, &types.MsgCustodyMint{
		MemberAddress: member, CustodyId: custody, RecipientAddress: f.to, Amount: shared.NewAmount(5), DepositReference: "IN-1",
	})
	if err != nil {
		return types.CustodyProposal{}, err
	}
	return f.get(response.ProposalId), nil
}

func (f *fixture) proposeResume(member string) (types.CustodyProposal, error) {
	response, err := f.msg.CustodyResumeIssuance(f.ctx, &types.MsgCustodyResumeIssuance{MemberAddress: member, CustodyId: 1, Reason: "checked"})
	if err != nil {
		return types.CustodyProposal{}, err
	}
	return f.get(response.ProposalId), nil
}

func (f *fixture) pauseIssuance(member string, custody uint64, reason string) (shared.MutationStatusV1, error) {
	response, err := f.msg.CustodyPauseIssuance(f.ctx, &types.MsgCustodyPauseIssuance{MemberAddress: member, CustodyId: custody, Reason: reason})
	if err != nil {
		return 0, err
	}
	return response.Status, nil
}

func TestAMintNeedsThreeMembers(t *testing.T) {
	f := newFixture(t)
	_, err := f.proposeMint(addressOf(0x99), 1)
	require.Error(t, err, "not a member")
	p, err := f.proposeMint(f.members[0], 1)
	require.NoError(t, err)
	_, err = f.approve(f.members[1], p)
	require.NoError(t, err)
	require.Equal(t, open, f.get(p.Id).Status)
	require.Empty(t, f.host.calls)
	_, err = f.approve(f.members[2], p)
	require.NoError(t, err)
	require.Equal(t, executed, f.get(p.Id).Status)
	require.Equal(t, []string{fmt.Sprintf("mint %d %s 5 IN-1", p.Id, f.to)}, f.host.calls)
}

func (f *fixture) proposeRemint(member string) types.CustodyProposal {
	f.t.Helper()
	response, err := f.msg.CustodyRemint(f.ctx, &types.MsgCustodyRemint{MemberAddress: member, CustodyId: 1, BurnSequence: 9, Reason: "returned"})
	require.NoError(f.t, err)
	return f.get(response.ProposalId)
}

func TestAMintAboveTheLimitOfTheDayIsRefused(t *testing.T) {
	f := newFixture(t)
	p, err := f.proposeMint(f.members[0], 1)
	require.NoError(t, err)
	_, err = f.approve(f.members[1], p)
	require.NoError(t, err)

	f.host.waits = true
	_, err = f.proposeMint(f.members[0], 1)
	require.ErrorIs(t, err, issuancetypes.ErrDailyLimit)
	_, err = f.approve(f.members[2], p)
	require.ErrorIs(t, err, issuancetypes.ErrDailyLimit, "the approval that would run it")
	require.Equal(t, open, f.get(p.Id).Status, "it never waits")
	require.Empty(t, f.host.calls)

	f.host.waits = false
	_, err = f.approve(f.members[2], p)
	require.NoError(t, err, "on a day with room")
	require.Equal(t, executed, f.get(p.Id).Status)
}

func TestEveryRemintWaits(t *testing.T) {
	f := newFixture(t)
	p := f.pass(f.proposeRemint(f.members[0]))
	require.Equal(t, waiting, p.Status, "although it is below the limit of the day")
	require.GreaterOrEqual(t, p.ExecutableTime, uint64(f.ctx.BlockTime().Unix())+48*60*60)
	wrong := f.pass(f.proposeRemint(f.members[1]))
	status, err := f.cancel(f.members[4], wrong.Id)
	require.NoError(t, err)
	require.Equal(t, cancelled, status, "one member who finds that the bank paid is enough")
	f.host.waits = true
	f.at(delaySeconds - 1)
	f.endBlock()
	require.Empty(t, f.host.calls)
	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, []string{fmt.Sprintf("remint %d 9", p.Id)}, f.host.calls, "it runs although the limit is used up")
	require.Equal(t, executed, f.get(p.Id).Status)
}

func TestAPauseHoldsForWhatWaits(t *testing.T) {
	f := newFixture(t)
	late, err := f.proposeMint(f.members[0], 1)
	require.NoError(t, err)
	early := f.pass(f.proposeRemint(f.members[0]))
	require.Equal(t, waiting, early.Status)

	status, err := f.pauseIssuance(f.members[4], 1, "a key is lost")
	require.NoError(t, err, "one member is enough")
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, status)
	status, err = f.pauseIssuance(f.members[3], 1, "again")
	require.NoError(t, err)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP, status)
	f.host.calls = nil

	_, err = f.proposeMint(f.members[0], 1)
	require.ErrorIs(t, err, issuancetypes.ErrPaused)
	_, err = f.approve(f.members[1], late)
	require.NoError(t, err)
	_, err = f.approve(f.members[2], late)
	require.ErrorIs(t, err, issuancetypes.ErrPaused, "the approval that would run it")

	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, failed, f.get(early.Id).Status)
	require.Empty(t, f.host.calls)
}

func TestOnlyAMemberOfTheIssuerStopsMints(t *testing.T) {
	f := newFixture(t)
	second := f.custody()
	second.Id = 2
	require.NoError(t, f.k.Custodies.Set(f.ctx, 2, second))
	for name, tc := range map[string]struct {
		member  string
		custody uint64
		reason  string
	}{
		"nobody":          {addressOf(0x99), 1, "r"},
		"the hot key":     {f.hot, 1, "r"},
		"another account": {f.members[0], 2, "r"},
		"no reason":       {f.members[0], 1, ""},
	} {
		_, err := f.pauseIssuance(tc.member, tc.custody, tc.reason)
		require.Error(t, err, name)
	}
	_, err := f.proposeMint(f.members[0], 2)
	require.ErrorIs(t, err, types.ErrActionNotAllowed, "another account does not mint, whatever its row says")
	require.False(t, f.host.paused)
}

func TestToResumeNeedsThreeMembers(t *testing.T) {
	f := newFixture(t)
	_, err := f.proposeResume(f.members[0])
	require.ErrorIs(t, err, issuancetypes.ErrNotPaused)
	_, err = f.pauseIssuance(f.members[0], 1, "stop")
	require.NoError(t, err)
	p, err := f.proposeResume(f.members[0])
	require.NoError(t, err)
	_, err = f.approve(f.members[1], p)
	require.NoError(t, err)
	require.True(t, f.host.paused)
	status, err := f.cancel(f.members[4], p.Id)
	require.NoError(t, err)
	require.Equal(t, open, status, "one member cannot keep the mints stopped")
	_, err = f.approve(f.members[2], p)
	require.NoError(t, err)
	require.Equal(t, executed, f.get(p.Id).Status)
	require.False(t, f.host.paused)
}

func TestHigherIssuanceLimitsWait(t *testing.T) {
	f := newFixture(t)
	propose := func(version uint64) (*types.MsgCustodySetIssuanceParamsResponse, error) {
		return f.msg.CustodySetIssuanceParams(f.ctx, &types.MsgCustodySetIssuanceParams{
			MemberAddress: f.members[0], CustodyId: 1, ExpectedVersion: version,
			MintLimit: shared.NewAmount(11), DailyMintLimit: shared.NewAmount(20), MinBurnAmount: shared.NewAmount(3),
		})
	}
	_, err := propose(2)
	require.ErrorIs(t, err, issuancetypes.ErrParamsVersion)
	response, err := propose(1)
	require.NoError(t, err)
	p := f.pass(f.get(response.ProposalId))
	require.Equal(t, waiting, p.Status)
	require.GreaterOrEqual(t, p.ExecutableTime, uint64(f.ctx.BlockTime().Unix())+48*60*60)
	f.at(delaySeconds)
	f.endBlock()
	require.Equal(t, []string{fmt.Sprintf("params %d 1 11 20 3", p.Id)}, f.host.calls)
}

func TestLowerIssuanceLimitsDoNotWait(t *testing.T) {
	for name, tc := range map[string]struct {
		mint, daily, burn uint64
		waits             bool
	}{
		"both lower":        {1, 2, 3, false},
		"no more mints":     {0, 0, 3, false},
		"one lower":         {10, 19, 3, false},
		"the same":          {10, 20, 3, true},
		"one higher":        {1, 21, 3, true},
		"a higher burn":     {1, 2, 4, true},
		"a lower burn":      {1, 2, 2, true},
		"a higher one mint": {11, 2, 3, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			response, err := f.msg.CustodySetIssuanceParams(f.ctx, &types.MsgCustodySetIssuanceParams{
				MemberAddress: f.members[0], CustodyId: 1, ExpectedVersion: 1,
				MintLimit: shared.NewAmount(tc.mint), DailyMintLimit: shared.NewAmount(tc.daily), MinBurnAmount: shared.NewAmount(tc.burn),
			})
			require.NoError(t, err)
			p := f.get(response.ProposalId)
			if tc.waits {
				require.Equal(t, waiting, f.pass(p).Status)
				status, err := f.cancel(f.members[4], p.Id)
				require.NoError(t, err)
				require.Equal(t, cancelled, status, "one member stops a loosening")
				return
			}
			status, err := f.cancel(f.members[4], p.Id)
			require.NoError(t, err)
			require.Equal(t, open, status, "one member cannot stop a tightening")
			require.Equal(t, executed, f.pass(p).Status)
			require.Len(t, f.host.calls, 1)
		})
	}
}

func TestAResumeEndsOnlyTheStopItWasWrittenFor(t *testing.T) {
	f := newFixture(t)
	stop := func(member int, want shared.MutationStatusV1) {
		t.Helper()
		status, err := f.pauseIssuance(f.members[member], 1, "stop")
		require.NoError(t, err)
		require.Equal(t, want, status)
	}
	const applied, noop = shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
	stop(4, applied)
	old, err := f.proposeResume(f.members[0])
	require.NoError(t, err)
	_, err = f.approve(f.members[1], old)
	require.NoError(t, err)
	stop(4, noop)
	require.Equal(t, open, f.get(old.Id).Status, "a member cannot hold off the resume by stopping again")
	used, err := f.proposeResume(f.members[2])
	require.NoError(t, err)
	require.Equal(t, executed, f.pass(used).Status)

	stop(4, applied)
	_, err = f.approve(f.members[2], old)
	require.ErrorIs(t, err, types.ErrProposalClosed)
	require.True(t, f.host.paused)
	require.Equal(t, cancelled, f.get(old.Id).Status)

	// So it is after an import, and the row is closed when it expires.
	fresh, err := f.proposeResume(f.members[0])
	require.NoError(t, err)
	gs, err := f.k.ExportGenesis(f.ctx)
	require.NoError(t, err)
	target := emptyFixture(t)
	require.NoError(t, target.k.InitGenesis(target.ctx, *gs))
	require.Equal(t, cancelled, target.get(old.Id).Status)
	require.Equal(t, open, target.get(fresh.Id).Status)
	require.Equal(t, executed, f.pass(fresh).Status)
	require.False(t, f.host.paused)
	f.at(lifetimeSeconds)
	f.endBlock()
	stored, err := f.k.Proposals.Get(f.ctx, old.Id)
	require.NoError(t, err)
	require.Equal(t, cancelled, stored.Status)
	require.NotZero(t, stored.FinishedHeight)
}

func TestAnyMemberClearsLimitsWrittenForOthers(t *testing.T) {
	f := newFixture(t)
	response, err := f.msg.CustodySetIssuanceParams(f.ctx, &types.MsgCustodySetIssuanceParams{
		MemberAddress: f.members[0], CustodyId: 1, ExpectedVersion: 1,
		MintLimit: shared.NewAmount(1), DailyMintLimit: shared.NewAmount(2), MinBurnAmount: shared.NewAmount(3),
	})
	require.NoError(t, err)
	f.host.version = 2
	p := f.get(response.ProposalId)
	_, err = f.approve(f.members[1], p)
	require.NoError(t, err)
	_, err = f.approve(f.members[2], p)
	require.ErrorIs(t, err, issuancetypes.ErrParamsVersion)
	status, err := f.cancel(f.members[4], p.Id)
	require.NoError(t, err)
	require.Equal(t, cancelled, status)
}
