package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	msgv1 "cosmossdk.io/api/cosmos/msg/v1"
	"cosmossdk.io/core/header"
	"cosmossdk.io/log"
	sdkmath "cosmossdk.io/math"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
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
	gogoproto "github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"
	protov2 "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/TrueOpen/node/internal/testutil/sessionfixture"
	"github.com/TrueOpen/node/internal/testutil/wirefixture"
	custodytypes "github.com/TrueOpen/node/x/custody/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// directGovernanceMsgTypeURLs are the governance messages a proposal may carry
// without the timelock: none of them sets a parameter of the economic model or
// pays from a protocol fund.
var directGovernanceMsgTypeURLs = []string{
	"/cosmos.bank.v1beta1.MsgSetSendEnabled",
	"/cosmos.bank.v1beta1.MsgUpdateParams",
	"/cosmos.distribution.v1beta1.MsgUpdateParams",
	"/cosmos.gov.v1.MsgExecLegacyContent",
	"/cosmos.upgrade.v1beta1.MsgCancelUpgrade",
	"/hub.v1.MsgSetModelAuditConfig",
	"/hub.v1.MsgSetModelStatus",
	"/hub.v1.MsgSetProfileStatus",
	"/hub.v1.MsgUpdateTimeoutBucket",
	"/shield.v1.MsgUpdateShieldParams",
	"/stakebook.v1.MsgResolveGatewayPenalty",
	"/task.v1.MsgReleaseAnchorBrake",
	"/task.v1.MsgResolvePendingCheatEffect",
	"/task.v1.MsgResolveVerifierPenalty",
	"/task.v1.MsgResumeModelEnvDispatch",
	"/task.v1.MsgRetryV1Quarantined",
	"/task.v1.MsgSetOperatorExemptValidators",
	"/task.v1.MsgSetReferenceVerifiers",
	"/timelock.v1.MsgQueueTimelocked",
}

// TestEveryGovernanceMessageIsClassified reads the signer field of every
// registered message. A message signed by "authority" is a governance message
// and has to be on exactly one of the two lists.
func TestEveryGovernanceMessageIsClassified(t *testing.T) {
	app := bootAppMinimal(t)
	var found []string
	for _, typeURL := range app.interfaceRegistry.ListImplementations(sdk.MsgInterfaceProtoName) {
		descriptor, err := gogoproto.HybridResolver.FindDescriptorByName(protoreflect.FullName(typeURL[1:]))
		require.NoError(t, err)
		signers, _ := protov2.GetExtension(descriptor.Options(), msgv1.E_Signer).([]string)
		if len(signers) == 1 && signers[0] == "authority" {
			found = append(found, typeURL)
		}
	}
	sort.Strings(found)
	want := append([]string{}, directGovernanceMsgTypeURLs...)
	for typeURL := range timelockedMsgTypeURLs {
		require.NotContains(t, directGovernanceMsgTypeURLs, typeURL)
		want = append(want, typeURL)
	}
	sort.Strings(want)
	require.Equal(t, want, found)
}

func mustPack(t *testing.T, messages ...sdk.Msg) []*codectypes.Any {
	t.Helper()
	packed := make([]*codectypes.Any, len(messages))
	for i, message := range messages {
		var err error
		packed[i], err = codectypes.NewAnyWithValue(message)
		require.NoError(t, err)
	}
	return packed
}

func submission(t *testing.T, messages ...sdk.Msg) sdk.Msg {
	t.Helper()
	return &govv1.MsgSubmitProposal{Messages: mustPack(t, messages...)}
}

func TestProposalTimelockDecorator(t *testing.T) {
	const authority = "gov"
	queue := func(messages ...sdk.Msg) sdk.Msg {
		return &timelocktypes.MsgQueueTimelocked{Authority: authority, Messages: mustPack(t, messages...)}
	}
	legacy := func(content govv1beta1.Content) sdk.Msg {
		message, err := govv1.NewLegacyContent(content, authority)
		require.NoError(t, err)
		return message
	}
	oldSubmission := func(content govv1beta1.Content) sdk.Msg {
		message, err := govv1beta1.NewMsgSubmitProposal(content, nil, sdk.AccAddress("proposer-address-020"))
		require.NoError(t, err)
		return message
	}
	hub, direct := &hubtypes.MsgUpdateHubParams{}, &hubtypes.MsgSetModelStatus{}
	spend, list := &hubtypes.ExecuteTreasurySpendV1{}, &hubtypes.ReplaceBuilderSetV1{}

	for name, tc := range map[string]struct {
		message sdk.Msg
		// refused is the error with the old contents retired, refusedBefore the
		// one while they are still in use.
		refused, refusedBefore string
	}{
		"not a proposal":             {&banktypes.MsgSend{}, "", ""},
		"a direct message":           {submission(t, direct), "", ""},
		"a wrapped message":          {submission(t, queue(hub, &tasktypes.MsgUpdateTaskParams{})), "", ""},
		"wrapped and direct":         {submission(t, direct, queue(hub)), "", ""},
		"unwrapped beside wrapped":   {submission(t, queue(hub), hub), "message 1: /hub.v1.MsgUpdateHubParams must be wrapped", "must be wrapped"},
		"unwrapped spend":            {submission(t, direct, &hubtypes.MsgTreasurySpend{}), "must be wrapped", "must be wrapped"},
		"unwrapped stakebook params": {submission(t, &stakebooktypes.MsgUpdateStakebookParams{}), "must be wrapped", "must be wrapped"},
		"unwrapped delay change":     {submission(t, &timelocktypes.MsgUpdateTimelockParams{}), "must be wrapped", "must be wrapped"},
		"unwrapped upgrade":          {submission(t, &upgradetypes.MsgSoftwareUpgrade{}), "must be wrapped", "must be wrapped"},
		"unwrapped voting rules":     {submission(t, &govv1.MsgUpdateParams{}), "must be wrapped", "must be wrapped"},
		"unwrapped validator limit":  {submission(t, &stakingtypes.MsgUpdateParams{}), "must be wrapped", "must be wrapped"},
		"unwrapped block limits":     {submission(t, &consensustypes.MsgUpdateParams{}), "must be wrapped", "must be wrapped"},
		"unwrapped account rules":    {submission(t, &authtypes.MsgUpdateParams{}), "must be wrapped", "must be wrapped"},
		"unwrapped jailing rules":    {submission(t, &slashingtypes.MsgUpdateParams{}), "must be wrapped", "must be wrapped"},
		"unwrapped circuit status":   {submission(t, &shieldtypes.MsgUpdateShieldCircuitStatus{}), "must be wrapped", "must be wrapped"},
		"wrapped circuit status":     {submission(t, queue(&shieldtypes.MsgUpdateShieldCircuitStatus{})), "", ""},
		"pausing the pool":           {submission(t, &shieldtypes.MsgUpdateShieldParams{}), "", ""},
		"wrapped upgrade":            {submission(t, queue(&upgradetypes.MsgSoftwareUpgrade{}, &govv1.MsgUpdateParams{})), "", ""},
		"withdrawn upgrade":          {submission(t, &upgradetypes.MsgCancelUpgrade{}), "", ""},
		"nested queue":               {submission(t, queue(queue(hub))), "cannot queue another one", "cannot queue another one"},
		"proposal in a proposal":     {submission(t, submission(t, hub)), "must be wrapped", "must be wrapped"},
		"proposal in a queue":        {submission(t, queue(submission(t, submission(t, hub)))), "must be wrapped", "must be wrapped"},
		"wrapped inner proposal":     {submission(t, submission(t, queue(hub))), "", ""},
		"wrapped content":            {submission(t, queue(legacy(&hubtypes.MintBondV1{}))), "cannot be timelocked", "cannot be timelocked"},
		"treasury content":           {submission(t, legacy(spend)), "ExecuteTreasurySpendV1 is retired", ""},
		"gateway list content":       {submission(t, legacy(list)), "ReplaceBuilderSetV1 is retired", ""},
		"validator content":          {submission(t, legacy(&hubtypes.MintBondV1{})), "", ""},
		"old treasury submission":    {oldSubmission(spend), "is retired", ""},
		"old submission inside":      {submission(t, oldSubmission(list)), "is retired", ""},
		"old validator submission":   {oldSubmission(&hubtypes.BurnBondV1{}), "", ""},
		"undecoded message":          {&govv1.MsgSubmitProposal{Messages: []*codectypes.Any{{TypeUrl: "/timelock.v1.MsgQueueTimelocked"}}}, "not decoded", "not decoded"},
		"empty message":              {&govv1.MsgSubmitProposal{Messages: []*codectypes.Any{nil}}, "empty message", "empty message"},
	} {
		t.Run(name, func(t *testing.T) {
			for retired, want := range map[bool]string{true: tc.refused, false: tc.refusedBefore} {
				guard := NewProposalTimelockDecorator(func(context.Context) (bool, error) { return retired, nil })
				reached := false
				_, err := guard.AnteHandle(sdk.Context{}, stubTx{msgs: []sdk.Msg{&banktypes.MsgSend{}, tc.message}}, false,
					func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) { reached = true; return ctx, nil })
				require.Equal(t, want == "", reached)
				if want == "" {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, want)
				}
			}
		})
	}

	unreadable := NewProposalTimelockDecorator(func(context.Context) (bool, error) { return false, errors.New("no params") })
	_, err := unreadable.AnteHandle(sdk.Context{}, stubTx{msgs: []sdk.Msg{submission(t, legacy(spend))}}, false, nil)
	require.ErrorContains(t, err, "no params")
}

// TestProposalTimelockGuardReadsTheHubSchema drives the guard app.New installs
// with a decoded transaction. It fails when app.New does not install it.
func TestProposalTimelockGuardReadsTheHubSchema(t *testing.T) {
	db := dbm.NewMemDB()
	t.Cleanup(func() { _ = db.Close() })
	app := New(log.NewNopLogger(), db, nil, false, smokeAppOptions(), baseapp.SetChainID(SimAppChainID))
	require.NoError(t, app.LoadLatestVersion())
	state, valHash := minimalGenesisMap(t, app)
	require.NoError(t, initChain(app, state))
	commitFirstBlocks(t, app, valHash, 1)
	ctx := app.NewUncachedContext(true, cmtproto.Header{Height: 2, ChainID: SimAppChainID})
	check := func(message sdk.Msg) error {
		builder := app.TxConfig().NewTxBuilder()
		require.NoError(t, builder.SetMsgs(message))
		raw, err := app.TxConfig().TxEncoder()(builder.GetTx())
		require.NoError(t, err)
		tx, err := app.TxConfig().TxDecoder()(raw)
		require.NoError(t, err)
		_, err = app.App.BaseApp.AnteHandler()(ctx, tx, false)
		require.Error(t, err, "the transaction has no fee and no signature")
		return err
	}
	content, err := govv1.NewLegacyContent(&hubtypes.ReplaceBuilderSetV1{ProposalId: 1}, app.GovKeeper.GetAuthority())
	require.NoError(t, err)
	old := &govv1.MsgSubmitProposal{Messages: mustPack(t, content), Proposer: app.GovKeeper.GetAuthority()}
	require.NotContains(t, check(old).Error(), "is retired")
	params, err := app.HubKeeper.Params.Get(ctx)
	require.NoError(t, err)
	params.SchemaVersion = hubParamsSchemaVersionWithoutContents
	require.NoError(t, app.HubKeeper.Params.Set(ctx, params))
	require.ErrorContains(t, check(old), "is retired")
	unwrapped := &govv1.MsgSubmitProposal{Messages: mustPack(t, &hubtypes.MsgReplaceBuilderSet{Authority: app.GovKeeper.GetAuthority()}), Proposer: app.GovKeeper.GetAuthority()}
	require.ErrorContains(t, check(unwrapped), "must be wrapped")
}

type timelockChain struct {
	t   *testing.T
	app *App
	now time.Time
}

func (c *timelockChain) context() sdk.Context {
	return c.app.NewUncachedContext(false, cmtproto.Header{ChainID: SimAppChainID, Height: c.app.LastBlockHeight() + 1, Time: c.now})
}

func (c *timelockChain) block(after time.Duration, txs ...[]byte) *abci.ResponseFinalizeBlock {
	c.t.Helper()
	c.now = c.now.Add(after)
	height := c.app.LastBlockHeight() + 1
	response, err := c.app.FinalizeBlock(&abci.RequestFinalizeBlock{Height: height, Time: c.now, Hash: testFinalizeBlockHash(height), Txs: txs})
	require.NoError(c.t, err)
	_, err = c.app.Commit()
	require.NoError(c.t, err)
	return response
}

func (c *timelockChain) operation(id uint64) timelocktypes.QueuedOperation {
	c.t.Helper()
	operation, err := c.app.TimelockKeeper.Operations.Get(c.context(), id)
	require.NoError(c.t, err)
	return operation
}

func countEvents(response *abci.ResponseFinalizeBlock, name string) int {
	count := 0
	for _, event := range response.Events {
		if event.Type == name {
			count++
		}
	}
	return count
}

// TestTimelockedProposalsRunOnTheRealChain passes proposals through x/gov, lets
// them wait, and exports and re-imports the chain while they do.
func TestTimelockedProposalsRunOnTheRealChain(t *testing.T) {
	app, voter := bootAppForGovTally(t)
	chain := &timelockChain{t: t, app: app, now: time.Unix(1_800_000_000, 0).UTC()}
	chain.block(0)
	authority := app.GovKeeper.GetAuthority()
	setSend := func(denom string) sdk.Msg {
		return banktypes.NewMsgSetSendEnabled(authority, []*banktypes.SendEnabled{{Denom: denom, Enabled: false}}, nil)
	}
	stored := func(app *App, ctx sdk.Context, denom string) bool {
		entry, found := app.BankKeeper.GetSendEnabledEntry(ctx, denom)
		return found && !entry.Enabled
	}

	pass := func(messages ...sdk.Msg) {
		ctx := chain.context()
		queue := &timelocktypes.MsgQueueTimelocked{Authority: authority, Messages: mustPack(t, messages...)}
		proposal, err := app.GovKeeper.SubmitProposal(ctx, []sdk.Msg{queue}, "", "timelocked", "timelocked", voter, false)
		require.NoError(t, err)
		require.NoError(t, app.GovKeeper.ActivateVotingPeriod(ctx, proposal))
		castVote(t, app, ctx, proposal.Id, voter, govv1.OptionYes)
	}
	pass(setSend("first"))
	pass(setSend("second"), &timelocktypes.MsgUpdateTimelockParams{ExpectedVersion: 99, Params: timelocktypes.DefaultParams(), Authority: authority})
	pass(setSend("third"))
	// These two need a later binary, so they are refused before the wait.
	pass(setSend("fourth"), &hubtypes.MsgTreasurySpend{Authority: authority})
	pass(&hubtypes.MsgReplaceBuilderSet{Authority: authority})
	params, err := app.GovKeeper.Params.Get(chain.context())
	require.NoError(t, err)
	response := chain.block(*params.VotingPeriod + time.Second)
	require.Equal(t, 3, countEvents(response, "timelock.v1.EventOperationQueued"))
	for id, status := range map[uint64]govv1.ProposalStatus{
		3: govv1.ProposalStatus_PROPOSAL_STATUS_PASSED, 4: govv1.ProposalStatus_PROPOSAL_STATUS_FAILED, 5: govv1.ProposalStatus_PROPOSAL_STATUS_FAILED,
	} {
		proposal, err := app.GovKeeper.Proposals.Get(chain.context(), id)
		require.NoError(t, err)
		require.Equal(t, status, proposal.Status, proposal.FailedReason)
		if status == govv1.ProposalStatus_PROPOSAL_STATUS_FAILED {
			require.Contains(t, proposal.FailedReason, "not implemented by this binary")
		}
	}
	require.False(t, stored(app, chain.context(), "first"), "a passed proposal does not act at once")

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
	first := &abci.RequestFinalizeBlock{Height: exported.Height, Time: copied.now, Hash: testFinalizeBlockHash(exported.Height)}
	_, err = copied.app.FinalizeBlock(first)
	require.NoError(t, err)
	_, err = copied.app.Commit()
	require.NoError(t, err)

	for name, chain := range map[string]*timelockChain{"original": chain, "imported": copied} {
		t.Run(name, func(t *testing.T) {
			chain.t = t
			chain.block(48*time.Hour - time.Second)
			require.Equal(t, timelocktypes.OperationStatus_OPERATION_STATUS_QUEUED, chain.operation(1).Status)
			response := chain.block(time.Second)
			require.Equal(t, 2, countEvents(response, "timelock.v1.EventOperationExecuted"))
			require.Equal(t, 1, countEvents(response, "timelock.v1.EventOperationFailed"))
			require.True(t, stored(chain.app, chain.context(), "first"))
			require.False(t, stored(chain.app, chain.context(), "second"), "the failed operation leaves nothing")
			require.True(t, stored(chain.app, chain.context(), "third"))
			require.Equal(t, uint32(1), chain.operation(2).FailedMessageIndex)
			chain.block(time.Second)
		})
	}
}

// The foundation proposes, the validators agree and nobody refuses: the emergency
// upgrade gets its plan through the real x/custody, x/staking and x/upgrade.
// anyCustody is an account that may take every seat.
type anyCustody custodytypes.Custody

func (c anyCustody) SeatAccount(context.Context, string, ...custodytypes.CustodyActionKind) (custodytypes.Custody, error) {
	return custodytypes.Custody(c), nil
}

func TestAnEmergencyUpgradeOnTheRealModules(t *testing.T) {
	app, ctx, _, _ := doubleSignChain(t)
	ctx = ctx.WithBlockTime(time.Unix(1_800_000_000, 0).UTC())
	move := func(seconds, blocks uint64) {
		height, now := ctx.BlockHeight()+int64(blocks), ctx.BlockTime().Add(time.Duration(seconds)*time.Second)
		ctx = ctx.WithBlockHeight(height).WithBlockTime(now).WithHeaderInfo(header.Info{Height: height, Time: now, ChainID: ctx.ChainID()})
	}
	move(0, 0)
	const (
		propose  = custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_PROPOSE_EMERGENCY
		withdraw = custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_WITHDRAW_EMERGENCY
		veto     = custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_VETO_EMERGENCY
		done     = custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED
		failed   = custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_FAILED
	)
	accounts := map[uint64]custodytypes.Custody{}
	for id, actions := range map[uint64][]custodytypes.CustodyActionKind{2: {propose, withdraw, veto}, 3: {propose, withdraw, veto}} {
		custody := custodytypes.Custody{
			Id: id, Address: custodytypes.CustodyAddress(id).String(), Name: "members", Threshold: 3, MemberVersion: 1, AllowedActions: actions,
			Limits: custodytypes.CustodyLimits{DailyLimit: shared.NewAmount(1), HotDailyLimit: shared.NewAmount(0), DelaySeconds: 172_800, ProposalLifetimeSeconds: 604_800},
		}
		for i := range byte(5) {
			custody.MemberAddresses = append(custody.MemberAddresses, testAccount(byte(id)*16+i).String())
		}
		require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, id, custody))
		require.NoError(t, app.CustodyKeeper.CustodyByAddress.Set(ctx, custodytypes.CustodyAddress(id), id))
		accounts[id] = custody
	}
	params, err := app.TimelockKeeper.Params.Get(ctx)
	require.NoError(t, err)
	params.CancellerAddress, params.EmergencyLaneEnabled = accounts[2].Address, true
	require.NoError(t, app.TimelockKeeper.Params.Set(ctx, params))

	// One validator is there already.
	first, err := app.StakingKeeper.GetAllValidators(ctx)
	require.NoError(t, err)
	require.Len(t, first, 1)
	firstOperator, err := sdk.ValAddressFromBech32(first[0].OperatorAddress)
	require.NoError(t, err)
	power, err := app.StakingKeeper.GetLastValidatorPower(ctx, firstOperator)
	require.NoError(t, err)
	add := func(seed byte, change func(*stakingtypes.Validator)) sdk.AccAddress {
		validator := first[0]
		operator := testAccount(seed)
		validator.OperatorAddress = sdk.ValAddress(operator).String()
		change(&validator)
		require.NoError(t, app.StakingKeeper.SetValidator(ctx, validator))
		if validator.IsBonded() {
			require.NoError(t, app.StakingKeeper.SetLastValidatorPower(ctx, sdk.ValAddress(operator), power))
		}
		return operator
	}
	operators := []sdk.AccAddress{sdk.AccAddress(firstOperator)}
	for seed := range byte(3) {
		operators = append(operators, add(0x90+seed, func(*stakingtypes.Validator) {}))
	}
	add(0xa0, func(v *stakingtypes.Validator) { v.Status = stakingtypes.Unbonded })
	add(0xa1, func(v *stakingtypes.Validator) {
		v.Status, v.Jailed, v.DelegatorShares = stakingtypes.Unbonded, true, sdkmath.LegacyZeroDec()
	})

	proposals := uint64(0)
	act := func(id uint64, status custodytypes.CustodyProposalStatus, message func(member string) sdk.Msg) {
		t.Helper()
		deliver := func(msg sdk.Msg) {
			t.Helper()
			_, err := app.MsgServiceRouter().Handler(msg)(ctx, msg)
			require.NoError(t, err)
		}
		members := accounts[id].MemberAddresses
		deliver(message(members[0]))
		proposals++
		for _, member := range members[1:3] {
			proposal, err := app.CustodyKeeper.Proposals.Get(ctx, proposals)
			require.NoError(t, err)
			require.Equal(t, custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_OPEN, proposal.Status)
			deliver(&custodytypes.MsgCustodyApprove{MemberAddress: member, CustodyId: id, ProposalId: proposals, ActionHash: proposal.ActionHash})
		}
		proposal, err := app.CustodyKeeper.Proposals.Get(ctx, proposals)
		require.NoError(t, err)
		require.Equal(t, status, proposal.Status, proposal.FailureReason)
	}
	proposeAs := func(id uint64, status custodytypes.CustodyProposalStatus, name string) {
		t.Helper()
		act(id, status, func(member string) sdk.Msg {
			return &custodytypes.MsgCustodyProposeEmergency{MemberAddress: member, CustodyId: id, Name: name, Binaries: []string{"linux/amd64:" + strings.Repeat("ab", 32)}, Reference: "TO-1"}
		})
	}
	latest := func() timelocktypes.EmergencyUpgrade {
		t.Helper()
		lane, err := app.TimelockKeeper.Emergency.Get(ctx)
		require.NoError(t, err)
		return *lane.Latest
	}
	sign := func(operator sdk.AccAddress) error {
		msg := &timelocktypes.MsgSignEmergencyUpgrade{ValidatorAddress: operator.String(), EmergencyId: latest().Id, ContentHash: latest().ContentHash}
		_, err := app.MsgServiceRouter().Handler(msg)(ctx, msg)
		return err
	}
	jail := func(operator sdk.AccAddress, jailed bool) {
		validator, err := app.StakingKeeper.GetValidator(ctx, sdk.ValAddress(operator))
		require.NoError(t, err)
		validator.Jailed = jailed
		require.NoError(t, app.StakingKeeper.SetValidator(ctx, validator))
	}
	wait := func() {
		t.Helper()
		move(1, 1)
		require.NoError(t, app.TimelockKeeper.EndBlocker(ctx))
		require.NotZero(t, latest().AgreedHeight)
		move(timelocktypes.EmergencyWaitSeconds, timelocktypes.EmergencyWaitBlocks)
		require.NoError(t, app.TimelockKeeper.EndBlocker(ctx))
	}

	proposeAs(2, failed, "fix")
	proposeAs(3, failed, "v0.6.21-tx-policy") // this binary has the handler
	proposeAs(3, done, "fix")
	require.Equal(t, uint32(4), latest().ValidatorCount, "neither the one that is not bonded nor the one that left")
	require.False(t, latest().SameGroup)
	require.ErrorIs(t, sign(testAccount(0xa0)), timelocktypes.ErrEmergencySigner)
	for _, operator := range operators[:3] {
		require.NoError(t, sign(operator))
	}
	jail(operators[0], true)
	move(1, 1)
	require.NoError(t, app.TimelockKeeper.EndBlocker(ctx))
	require.Zero(t, latest().AgreedHeight, "a jailed validator does not count")
	jail(operators[0], false)
	wait()
	plan, err := app.UpgradeKeeper.GetUpgradePlan(ctx)
	require.NoError(t, err)
	require.Equal(t, "fix", plan.Name)
	require.Equal(t, ctx.BlockHeight()+int64(timelocktypes.EmergencyPreparationBlocks), plan.Height)

	act(2, done, func(member string) sdk.Msg {
		return &custodytypes.MsgCustodyVetoEmergency{MemberAddress: member, CustodyId: 2, EmergencyId: 1, Reason: "not agreed"}
	})
	_, err = app.UpgradeKeeper.GetUpgradePlan(ctx)
	require.ErrorIs(t, err, upgradetypes.ErrNoUpgradePlanFound)
	require.Equal(t, timelocktypes.EmergencyStatus_EMERGENCY_STATUS_VETOED, latest().Status)

	move(timelocktypes.EmergencyCooldownSeconds, 1)
	proposeAs(3, done, "fix2")
	act(3, done, func(member string) sdk.Msg {
		return &custodytypes.MsgCustodyWithdrawEmergency{MemberAddress: member, CustodyId: 3, EmergencyId: 2, Reason: "wrong digest"}
	})
	require.Equal(t, timelocktypes.EmergencyStatus_EMERGENCY_STATUS_WITHDRAWN, latest().Status)

	// On a mainnet the foundation needs three of five, also if x/custody should ask for
	// less one day.
	for size, enough := range map[[2]int]bool{{5, 3}: true, {4, 3}: false, {5, 2}: false} {
		lenient := emergencySeats{anyCustody{MemberAddresses: accounts[3].MemberAddresses[:size[0]], Threshold: uint32(size[1])}}
		_, err := lenient.EmergencyFoundation(ctx.WithChainID("trueopen-1"))
		require.Equal(t, enough, err == nil, size)
		_, err = lenient.EmergencyFoundation(ctx)
		require.NoError(t, err)
	}
	seats := emergencySeats{app.CustodyKeeper}
	mainnet := ctx.WithChainID("trueopen-1")
	_, err = seats.EmergencyFoundation(mainnet)
	require.NoError(t, err)
	small := accounts[3]
	small.MemberAddresses = small.MemberAddresses[:4]
	require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, 3, small))
	_, err = seats.EmergencyFoundation(mainnet)
	require.Error(t, err)
	small = accounts[3]
	small.AllowedActions = []custodytypes.CustodyActionKind{veto}
	require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, 3, small))
	_, err = seats.EmergencyFoundation(ctx)
	require.ErrorIs(t, err, custodytypes.ErrActionNotAllowed)
	_, err = seats.EmergencyCanceller(ctx, testAccount(1).String())
	require.ErrorIs(t, err, custodytypes.ErrNotFound)

	// The old way past the wait is shut.
	expedite := &custodytypes.MsgCustodyExpediteUpgrade{MemberAddress: accounts[2].MemberAddresses[0], CustodyId: 2, OperationId: 1, Reason: "fault"}
	_, err = app.MsgServiceRouter().Handler(expedite)(ctx, expedite)
	require.Error(t, err)
}

// While parameters of the node wait, nothing about them changes and the members of the
// canceller's account can still send their transactions.
func TestQueuedNodeParametersCanBeCancelled(t *testing.T) {
	app, ctx, _, _ := doubleSignChain(t)
	chain := &timelockChain{t: t, app: app, now: ctx.BlockTime()}
	chain.block(0)
	authority := app.GovKeeper.GetAuthority()

	ctx = chain.context()
	delegations, err := app.StakingKeeper.GetAllDelegations(ctx)
	require.NoError(t, err)
	voter := sdk.MustAccAddressFromBech32(delegations[0].DelegatorAddress)
	custody := custodytypes.Custody{
		Id: 2, Address: custodytypes.CustodyAddress(2).String(), Name: "canceller", Threshold: 2, MemberVersion: 1,
		AllowedActions: []custodytypes.CustodyActionKind{custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED},
		Limits:         custodytypes.CustodyLimits{DailyLimit: shared.NewAmount(1), HotDailyLimit: shared.NewAmount(0), DelaySeconds: 172_800, ProposalLifetimeSeconds: 604_800},
	}
	members := []feeExemptKey{newFeeExemptKey(0x61), newFeeExemptKey(0x62), newFeeExemptKey(0x63)}
	for _, member := range members {
		custody.MemberAddresses = append(custody.MemberAddresses, member.addr.String())
		app.AuthKeeper.SetAccount(ctx, app.AuthKeeper.NewAccountWithAddress(ctx, member.addr))
	}
	require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, custody.Id, custody))
	require.NoError(t, app.CustodyKeeper.CustodyByAddress.Set(ctx, custodytypes.CustodyAddress(custody.Id), custody.Id))
	timelock, err := app.TimelockKeeper.Params.Get(ctx)
	require.NoError(t, err)
	timelock.CancellerAddress = custody.Address
	require.NoError(t, app.TimelockKeeper.Params.Set(ctx, timelock))

	accounts := app.AuthKeeper.GetParams(ctx)
	accounts.TxSizeCostPerByte++
	jailing, err := app.SlashingKeeper.GetParams(ctx)
	require.NoError(t, err)
	jailing.SignedBlocksWindow++
	blocks := *simtestutil.DefaultConsensusParams
	limits := *blocks.Block
	limits.MaxGas = 50_000_000
	newLimits := &consensustypes.MsgUpdateParams{Authority: authority, Block: &limits, Evidence: blocks.Evidence, Validator: blocks.Validator}
	newRules := []sdk.Msg{&authtypes.MsgUpdateParams{Authority: authority, Params: accounts}, &slashingtypes.MsgUpdateParams{Authority: authority, Params: jailing}}
	for _, messages := range [][]sdk.Msg{append([]sdk.Msg{newLimits}, newRules...), {newLimits}} {
		queue := &timelocktypes.MsgQueueTimelocked{Authority: authority, Messages: mustPack(t, messages...)}
		proposal, err := app.GovKeeper.SubmitProposal(ctx, []sdk.Msg{queue}, "", "node", "node", voter, false)
		require.NoError(t, err)
		require.NoError(t, app.GovKeeper.ActivateVotingPeriod(ctx, proposal))
		castVote(t, app, ctx, proposal.Id, voter, govv1.OptionYes)
	}
	rules, err := app.GovKeeper.Params.Get(ctx)
	require.NoError(t, err)
	inForce := func() (int64, uint64, int64) {
		limits := app.App.BaseApp.GetConsensusParams(chain.context())
		jailing, err := app.SlashingKeeper.GetParams(chain.context())
		require.NoError(t, err)
		return limits.Block.MaxGas, app.AuthKeeper.GetParams(chain.context()).TxSizeCostPerByte, jailing.SignedBlocksWindow
	}
	gas, size, window := inForce()
	require.NotEqual(t, limits.MaxGas, gas)
	unchanged := func() {
		t.Helper()
		nowGas, nowSize, nowWindow := inForce()
		require.Equal(t, []any{gas, size, window}, []any{nowGas, nowSize, nowWindow})
	}

	chain.block(*rules.VotingPeriod + time.Second)
	for id := uint64(1); id <= 2; id++ {
		require.Equal(t, timelocktypes.OperationStatus_OPERATION_STATUS_QUEUED, chain.operation(id).Status)
	}
	unchanged()
	send := func(member feeExemptKey, message sdk.Msg) {
		t.Helper()
		ctx := chain.context()
		raw, err := app.TxConfig().TxEncoder()(signFeeExemptTx(t, app, ctx, member, nil, 1_000_000, message))
		require.NoError(t, err)
		response := chain.block(time.Second, raw)
		require.Len(t, response.TxResults, 1)
		require.Zero(t, response.TxResults[0].Code, response.TxResults[0].Log)
	}
	send(members[0], &custodytypes.MsgCustodyCancelTimelocked{MemberAddress: custody.MemberAddresses[0], CustodyId: custody.Id, OperationId: 1, Reason: "not agreed"})
	proposal, err := app.CustodyKeeper.Proposals.Get(chain.context(), 1)
	require.NoError(t, err)
	send(members[1], &custodytypes.MsgCustodyApprove{MemberAddress: custody.MemberAddresses[1], CustodyId: custody.Id, ProposalId: 1, ActionHash: proposal.ActionHash})
	require.Equal(t, timelocktypes.OperationStatus_OPERATION_STATUS_CANCELLED, chain.operation(1).Status)
	unchanged()

	chain.block(48 * time.Hour)
	require.Equal(t, timelocktypes.OperationStatus_OPERATION_STATUS_EXECUTED, chain.operation(2).Status, chain.operation(2).FailureReason)
	nowGas, nowSize, nowWindow := inForce()
	require.Equal(t, []any{limits.MaxGas, size, window}, []any{nowGas, nowSize, nowWindow}, "only what nobody cancelled")
}

// TestCancelTimelockedMatchesPinnedWire checks the wallet signing bytes against
// testdata/timelock/v1 of the pinned wire module.
func TestCancelTimelockedMatchesPinnedWire(t *testing.T) {
	app := bootAppMinimal(t)
	raw := wirefixture.Read(t, "../timelock/v1", "wallet_messages_amino_v1.json")
	var document struct {
		Cases []sessionfixture.AminoCase `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &document))
	index := slices.IndexFunc(document.Cases, func(c sessionfixture.AminoCase) bool { return c.Name == "cancel_timelocked" })
	require.GreaterOrEqual(t, index, 0)
	vector := document.Cases[index]
	builder := app.TxConfig().NewTxBuilder()
	require.NoError(t, builder.SetMsgs(&timelocktypes.MsgCancelTimelocked{
		CancellerAddress: "trueopen1rfjz7r3u8t65teavh5utquj3kwvsj983p3jclz", OperationId: 7, Reason: "wrong recipient",
	}))
	builder.SetFeeAmount(sdk.NewCoins(sdk.NewInt64Coin(shared.NativeDenom, 12345)))
	builder.SetGasLimit(200000)
	doc, err := canonicalAminoSignDoc(app.LegacyAmino(), "trueopen-golden-1", 7, 9, builder.GetTx())
	require.NoError(t, err)
	require.Equal(t, vector.Canonical, string(doc))
	typed, err := buildWeb3TypedData(424242, doc)
	require.NoError(t, err)
	digest, err := web3TypedDataHash(typed)
	require.NoError(t, err)
	require.Equal(t, vector.Digest, hex.EncodeToString(digest))
}

func TestShortenTestnetTimelock(t *testing.T) {
	app := bootAppMinimal(t)
	for _, tc := range []struct {
		chainID string
		want    uint64
	}{
		{"trueopen-1", timelocktypes.MainnetMinDelaySeconds},
		{"trueopen-testnet-1", timelocktypes.RecommendedTestnetDelaySeconds},
	} {
		ctx := app.NewUncachedContext(false, cmtproto.Header{ChainID: tc.chainID, Height: 2})
		require.NoError(t, app.shortenTestnetTimelock(ctx))
		params, err := app.TimelockKeeper.Params.Get(ctx)
		require.NoError(t, err)
		require.Equal(t, tc.want, params.DelaySeconds)
	}
}
