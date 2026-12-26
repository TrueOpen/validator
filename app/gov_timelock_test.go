package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"testing"
	"time"

	msgv1 "cosmossdk.io/api/cosmos/msg/v1"
	"cosmossdk.io/log"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	gogoproto "github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"
	protov2 "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/TrueOpen/node/internal/testutil/sessionfixture"
	"github.com/TrueOpen/node/internal/testutil/wirefixture"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
	tasktypes "github.com/TrueOpen/node/x/task/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// directGovernanceMsgTypeURLs are the governance messages a proposal may carry
// without the timelock: none of them sets a parameter of the economic model or
// pays from a protocol fund.
var directGovernanceMsgTypeURLs = []string{
	"/cosmos.auth.v1beta1.MsgUpdateParams",
	"/cosmos.bank.v1beta1.MsgSetSendEnabled",
	"/cosmos.bank.v1beta1.MsgUpdateParams",
	"/cosmos.consensus.v1.MsgUpdateParams",
	"/cosmos.distribution.v1beta1.MsgUpdateParams",
	"/cosmos.gov.v1.MsgExecLegacyContent",
	"/cosmos.gov.v1.MsgUpdateParams",
	"/cosmos.slashing.v1beta1.MsgUpdateParams",
	"/cosmos.staking.v1beta1.MsgUpdateParams",
	"/cosmos.upgrade.v1beta1.MsgCancelUpgrade",
	"/cosmos.upgrade.v1beta1.MsgSoftwareUpgrade",
	"/hub.v1.MsgSetModelAuditConfig",
	"/hub.v1.MsgSetModelStatus",
	"/hub.v1.MsgSetProfileStatus",
	"/hub.v1.MsgUpdateTimeoutBucket",
	"/shield.v1.MsgUpdateShieldCircuitStatus",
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

// TestProposalTimelockGuardReadsTheHubSchema installs the guard the way the
// application does and drives it with a decoded transaction.
func TestProposalTimelockGuardReadsTheHubSchema(t *testing.T) {
	db := dbm.NewMemDB()
	t.Cleanup(func() { _ = db.Close() })
	app := New(log.NewNopLogger(), db, nil, false, smokeAppOptions(), baseapp.SetChainID(SimAppChainID))
	app.installProposalTimelockGuard()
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

func (c *timelockChain) block(after time.Duration) *abci.ResponseFinalizeBlock {
	c.t.Helper()
	c.now = c.now.Add(after)
	height := c.app.LastBlockHeight() + 1
	response, err := c.app.FinalizeBlock(&abci.RequestFinalizeBlock{Height: height, Time: c.now, Hash: testFinalizeBlockHash(height)})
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

// TestCancelTimelockedMatchesPinnedWire checks the wallet signing bytes against
// testdata/timelock/v1 of the pinned wire module.
func TestCancelTimelockedMatchesPinnedWire(t *testing.T) {
	app := bootAppMinimal(t)
	raw := wirefixture.Read(t, "../timelock/v1", "wallet_messages_amino_v1.json")
	var document struct {
		Cases []sessionfixture.AminoCase `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &document))
	require.Len(t, document.Cases, 1)
	vector := document.Cases[0]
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
