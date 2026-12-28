package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"testing"
	"time"

	msgv1 "cosmossdk.io/api/cosmos/msg/v1"
	"cosmossdk.io/log"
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

// Upgrades and voting rules wait like the economic rules do. Three of the five
// members of the canceller's account let one upgrade run early, once, and nothing else.
func TestTheCancellerExpeditesOnlyAPassedUpgrade(t *testing.T) {
	app, ctx, _, _ := doubleSignChain(t)
	chain := &timelockChain{t: t, app: app, now: ctx.BlockTime()}
	chain.block(0)
	authority := app.GovKeeper.GetAuthority()

	ctx = chain.context()
	delegations, err := app.StakingKeeper.GetAllDelegations(ctx)
	require.NoError(t, err)
	require.Len(t, delegations, 1)
	voter := sdk.MustAccAddressFromBech32(delegations[0].DelegatorAddress)
	custody := custodytypes.Custody{
		Id: 2, Address: custodytypes.CustodyAddress(2).String(), Name: "canceller", Threshold: 3, MemberVersion: 1,
		AllowedActions: []custodytypes.CustodyActionKind{
			custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_CANCEL_TIMELOCKED, custodytypes.CustodyActionKind_CUSTODY_ACTION_KIND_EXPEDITE_UPGRADE,
		},
		Limits: custodytypes.CustodyLimits{DailyLimit: shared.NewAmount(1), HotDailyLimit: shared.NewAmount(0), DelaySeconds: 172_800, ProposalLifetimeSeconds: 604_800},
	}
	for i := range byte(5) {
		custody.MemberAddresses = append(custody.MemberAddresses, testAccount(0x51+i).String())
	}
	require.NoError(t, app.CustodyKeeper.Custodies.Set(ctx, custody.Id, custody))
	require.NoError(t, app.CustodyKeeper.CustodyByAddress.Set(ctx, custodytypes.CustodyAddress(custody.Id), custody.Id))
	params, err := app.TimelockKeeper.Params.Get(ctx)
	require.NoError(t, err)
	params.CancellerAddress = custody.Address
	require.NoError(t, app.TimelockKeeper.Params.Set(ctx, params))

	rules, err := app.GovKeeper.Params.Get(ctx)
	require.NoError(t, err)
	changed := rules
	changed.Quorum = "0.4"
	height := app.LastBlockHeight()
	upgrade := func(name string, at int64) sdk.Msg {
		return &upgradetypes.MsgSoftwareUpgrade{Authority: authority, Plan: upgradetypes.Plan{Name: name, Height: at}}
	}
	newRules := &govv1.MsgUpdateParams{Authority: authority, Params: changed}
	for _, messages := range [][]sdk.Msg{
		{upgrade("urgent", height+1_000)}, {newRules}, {upgrade("mixed", height+1_000), newRules}, {upgrade("late", height+4)},
	} {
		queue := &timelocktypes.MsgQueueTimelocked{Authority: authority, Messages: mustPack(t, messages...)}
		proposal, err := app.GovKeeper.SubmitProposal(ctx, []sdk.Msg{queue}, "", "upgrade", "upgrade", voter, false)
		require.NoError(t, err)
		require.NoError(t, app.GovKeeper.ActivateVotingPeriod(ctx, proposal))
		castVote(t, app, ctx, proposal.Id, voter, govv1.OptionYes)
	}
	proposals := uint64(0)
	expedite := func(id uint64, approvals int) custodytypes.CustodyProposal {
		t.Helper()
		ctx := chain.context()
		deliver := func(msg sdk.Msg) {
			t.Helper()
			_, err := app.MsgServiceRouter().Handler(msg)(ctx, msg)
			require.NoError(t, err)
		}
		deliver(&custodytypes.MsgCustodyExpediteUpgrade{MemberAddress: custody.MemberAddresses[0], CustodyId: custody.Id, OperationId: id, Reason: "stops a fault"})
		proposals++
		for _, member := range custody.MemberAddresses[1:approvals] {
			proposal, err := app.CustodyKeeper.Proposals.Get(ctx, proposals)
			require.NoError(t, err)
			deliver(&custodytypes.MsgCustodyApprove{MemberAddress: member, CustodyId: custody.Id, ProposalId: proposals, ActionHash: proposal.ActionHash})
		}
		proposal, err := app.CustodyKeeper.Proposals.Get(ctx, proposals)
		require.NoError(t, err)
		return proposal
	}
	const (
		opened = custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_OPEN
		done   = custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_EXECUTED
		failed = custodytypes.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_FAILED
	)
	plan := func() string {
		plan, err := app.UpgradeKeeper.GetUpgradePlan(chain.context())
		if errors.Is(err, upgradetypes.ErrNoUpgradePlanFound) {
			return ""
		}
		require.NoError(t, err)
		return plan.Name
	}
	quorum := func() string {
		params, err := app.GovKeeper.Params.Get(chain.context())
		require.NoError(t, err)
		return params.Quorum
	}

	require.Equal(t, failed, expedite(1, 3).Status, "no proposal has passed")
	chain.block(*rules.VotingPeriod + time.Second)
	for id := uint64(1); id <= 4; id++ {
		require.Equal(t, timelocktypes.OperationStatus_OPERATION_STATUS_QUEUED, chain.operation(id).Status)
	}
	require.Equal(t, opened, expedite(1, 2).Status, "two members are not enough")
	chain.block(time.Second)
	require.Empty(t, plan())
	require.Equal(t, rules.Quorum, quorum())

	require.Equal(t, failed, expedite(2, 3).Status, "voting rules always wait")
	require.Equal(t, failed, expedite(3, 3).Status, "also when an upgrade is beside them")
	require.Equal(t, done, expedite(1, 3).Status)
	require.Equal(t, failed, expedite(1, 3).Status, "due already")
	require.Empty(t, plan(), "it runs at the end of the block")
	now := uint64(chain.now.Unix())
	response := chain.block(0)
	require.Equal(t, 1, countEvents(response, "timelock.v1.EventOperationExecuted"))
	require.Equal(t, "urgent", plan())
	operation := chain.operation(1)
	require.Equal(t, timelocktypes.OperationStatus_OPERATION_STATUS_EXECUTED, operation.Status)
	require.Equal(t, now, operation.ExecutableTime)
	require.Equal(t, custody.Address, operation.ExpeditedByAddress)
	require.Equal(t, "stops a fault", operation.ExpediteReason)
	require.Equal(t, operation.FinishedHeight, operation.ExpeditedHeight)
	require.NoError(t, operation.Validate())
	require.Equal(t, failed, expedite(1, 3).Status, "an approval works once")
	_, err = app.ExportAppStateAndValidators(false, nil, nil)
	require.NoError(t, err)

	chain.block(48*time.Hour - 3*time.Second)
	require.Equal(t, rules.Quorum, quorum())
	chain.block(3 * time.Second)
	require.Equal(t, "0.4", quorum())
	require.Equal(t, timelocktypes.OperationStatus_OPERATION_STATUS_FAILED, chain.operation(4).Status)
	require.Contains(t, chain.operation(4).FailureReason, "in the past", "the height of an upgrade has to leave room for the wait")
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
