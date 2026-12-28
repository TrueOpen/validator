package app

// Submission-time check that keeps the economic rules behind the governance
// timelock.
//
// x/gov executes the messages of a proposal in the block the proposal passes in.
// A message that changes the economic rules or how votes are counted, pays from a
// protocol fund, or replaces the software, has to wait in x/timelock first, so a proposal must carry it inside
// MsgQueueTimelocked. This decorator refuses the proposal that does not.
//
// It is an ante decorator for the reasons given in gov_proposal_ante.go. The one
// thing it reads from state is whether the typed treasury and gateway-list
// contents are retired, which HubParamsV2.schema_version decides.
//
// A proposal can itself carry MsgSubmitProposal, signed by the governance
// account, and the ante chain never sees that inner proposal when it is
// submitted. The check therefore descends into it. x/authz and x/group are not
// part of this chain; a module that carries messages has to be added here.

import (
	"context"
	"fmt"

	errorsmod "cosmossdk.io/errors"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	timelocktypes "github.com/TrueOpen/node/x/timelock/types"
)

// timelockedMsgTypeURLs lists the messages a proposal may only carry inside
// MsgQueueTimelocked: every governed economic parameter set, every payment from a
// protocol fund, the subsidy lists, and the gateway list. MsgUpdateTimelockParams
// is one of them, because a proposal could otherwise shorten the delay at once.
//
// The software and the voting rules are on the list since 2026-12-27 (item 12 of the
// owner's decisions of that day): a proposal could otherwise lower what a vote needs
// and let the next one replace the program at once. x/staking's max_validators says
// who can vote, x/slashing who stays a validator, and x/consensus and x/auth which
// transactions the chain takes. All of these stay as they are while an operation waits.
// The canceller's custody account can let a queued upgrade, and nothing else, run
// without the rest of the wait. Withdrawing an upgrade does not wait.
//
// TestEveryGovernanceMessageIsClassified fails when a governance message is
// added without deciding whether it belongs here.
var timelockedMsgTypeURLs = map[string]bool{
	"/emission.v1.MsgUpdateEmissionParams":       true,
	"/emission.v1.MsgSetWhitelistEntry":          true,
	"/emission.v1.MsgSetSubsidyPayer":            true,
	"/emission.v1.MsgSpendOverflowVault":         true,
	"/stakebook.v1.MsgUpdateStakebookParams":     true,
	"/stakebook.v1.MsgRemoveBlacklistEntry":      true,
	"/timelock.v1.MsgUpdateTimelockParams":       true,
	"/hub.v1.MsgUpdateHubParams":                 true,
	"/hub.v1.MsgTreasurySpend":                   true,
	"/hub.v1.MsgReplaceBuilderSet":               true,
	"/task.v1.MsgUpdateTaskParams":               true,
	"/task.v1.MsgDecideQuotaRefunds":             true,
	"/cosmos.upgrade.v1beta1.MsgSoftwareUpgrade": true,
	"/cosmos.gov.v1.MsgUpdateParams":             true,
	"/cosmos.staking.v1beta1.MsgUpdateParams":    true,
	"/hub.v1.MsgUpdateTxPolicy":                  true,
	"/cosmos.slashing.v1beta1.MsgUpdateParams":   true,
	"/cosmos.consensus.v1.MsgUpdateParams":       true,
	"/cosmos.auth.v1beta1.MsgUpdateParams":       true,
	// A circuit that is disabled never comes back, and what is still in the pool may
	// need it to leave. In a hurry MsgUpdateShieldParams pauses the pool at once.
	"/shield.v1.MsgUpdateShieldCircuitStatus": true,
	// The community pool collects a share of the transaction fees.
	"/cosmos.distribution.v1beta1.MsgCommunityPoolSpend": true,
}

// hubParamsSchemaVersionWithoutContents is the HubParamsV2 schema version from
// which ExecuteTreasurySpendV1 and ReplaceBuilderSetV1 are replaced by messages.
const hubParamsSchemaVersionWithoutContents = uint32(4)

// ProposalTimelockDecorator rejects governance proposals that would run an
// economic message without the delay.
type ProposalTimelockDecorator struct {
	contentsRetired func(context.Context) (bool, error)
}

// NewProposalTimelockDecorator takes the reader that says whether the typed
// treasury and gateway-list contents are retired.
func NewProposalTimelockDecorator(contentsRetired func(context.Context) (bool, error)) ProposalTimelockDecorator {
	return ProposalTimelockDecorator{contentsRetired: contentsRetired}
}

func (app *App) proposalTimelockDecorator() ProposalTimelockDecorator {
	return NewProposalTimelockDecorator(func(ctx context.Context) (bool, error) {
		params, err := app.HubKeeper.Params.Get(ctx)
		return params.SchemaVersion >= hubParamsSchemaVersionWithoutContents, err
	})
}

// installProposalTimelockGuard puts the check in front of the ante handler that
// is already installed.
func (app *App) installProposalTimelockGuard() {
	existing := app.App.BaseApp.AnteHandler()
	if existing == nil {
		return
	}
	guard := app.proposalTimelockDecorator()
	app.App.BaseApp.SetAnteHandler(func(ctx sdk.Context, tx sdk.Tx, simulate bool) (sdk.Context, error) {
		return guard.AnteHandle(ctx, tx, simulate, existing)
	})
}

// shortenTestnetTimelock is for the upgrade that adds the timelock store: a test
// network starts with a short delay, so that a parameter change does not take
// two days. A mainnet keeps the default.
func (app *App) shortenTestnetTimelock(ctx sdk.Context) error {
	if shieldtypes.RequiresMainnetSafeguards(ctx.ChainID()) {
		return nil
	}
	params, err := app.TimelockKeeper.Params.Get(ctx)
	if err != nil {
		return err
	}
	params.DelaySeconds = timelocktypes.RecommendedTestnetDelaySeconds
	return app.TimelockKeeper.Params.Set(ctx, params)
}

// AnteHandle implements the ante decorator contract.
func (d ProposalTimelockDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	if tx != nil {
		for _, msg := range tx.GetMsgs() {
			if err := d.checkSubmission(ctx, msg); err != nil {
				return ctx, errorsmod.Wrap(govtypes.ErrInvalidProposalMsg, err.Error())
			}
		}
	}
	return next(ctx, tx, simulate)
}

// checkSubmission looks into the message when it submits a proposal.
func (d ProposalTimelockDecorator) checkSubmission(ctx context.Context, msg sdk.Msg) error {
	switch submit := msg.(type) {
	case *govv1.MsgSubmitProposal:
		return d.checkMessages(ctx, submit.Messages, false)
	case *govv1beta1.MsgSubmitProposal:
		return d.checkContent(ctx, submit.GetContent())
	}
	return nil
}

func (d ProposalTimelockDecorator) checkMessages(ctx context.Context, packed []*codectypes.Any, timelocked bool) error {
	for i, message := range packed {
		if err := d.checkMessage(ctx, message, timelocked); err != nil {
			return fmt.Errorf("message %d: %w", i, err)
		}
	}
	return nil
}

func (d ProposalTimelockDecorator) checkMessage(ctx context.Context, packed *codectypes.Any, timelocked bool) error {
	if packed == nil {
		return fmt.Errorf("empty message")
	}
	if timelockedMsgTypeURLs[packed.TypeUrl] {
		if timelocked {
			return nil
		}
		return fmt.Errorf("%s must be wrapped in %s", packed.TypeUrl, sdk.MsgTypeURL(&timelocktypes.MsgQueueTimelocked{}))
	}
	switch msg := packed.GetCachedValue().(type) {
	case nil:
		// The transaction decoder unpacks every message, so this is not one it
		// produced.
		return fmt.Errorf("%s is not decoded", packed.TypeUrl)
	case *timelocktypes.MsgQueueTimelocked:
		if timelocked {
			return fmt.Errorf("a timelocked operation cannot queue another one")
		}
		return d.checkMessages(ctx, msg.Messages, true)
	case *govv1.MsgExecLegacyContent:
		if timelocked {
			return fmt.Errorf("a legacy proposal content cannot be timelocked")
		}
		content, err := govv1.LegacyContentFromMessage(msg)
		if err != nil {
			return err
		}
		return d.checkContent(ctx, content)
	case sdk.Msg:
		return d.checkSubmission(ctx, msg)
	}
	return nil
}

// checkContent refuses the two contents that messages replace, once they do.
// Before that the messages are refused by x/hub, so the contents have to work.
func (d ProposalTimelockDecorator) checkContent(ctx context.Context, content govv1beta1.Content) error {
	switch content.(type) {
	case *hubtypes.ExecuteTreasurySpendV1, *hubtypes.ReplaceBuilderSetV1:
	default:
		return nil
	}
	retired, err := d.contentsRetired(ctx)
	if err != nil {
		return err
	}
	if retired {
		return fmt.Errorf("%s is retired: use its message inside %s", content.ProposalType(), sdk.MsgTypeURL(&timelocktypes.MsgQueueTimelocked{}))
	}
	return nil
}
