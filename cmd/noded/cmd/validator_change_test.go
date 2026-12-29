package cmd

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/cometbft/cometbft/privval"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module/testutil"
	"github.com/cosmos/cosmos-sdk/x/gov"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

// The files go from the machine of the new validator to the proposal without a chain.
func TestValidatorChangeFiles(t *testing.T) {
	home, operator := t.TempDir(), sdk.AccAddress(bytes.Repeat([]byte{7}, 20)).String()
	require.NoError(t, os.MkdirAll(filepath.Join(home, "config"), 0o755))
	run := func(args ...string) ([]byte, error) {
		root := NewRootCmd()
		root.PersistentFlags().String("home", home, "")
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&bytes.Buffer{})
		root.SetArgs(append([]string{"validator-change"}, args...))
		err := root.Execute()
		return out.Bytes(), err
	}
	candidate := []string{"candidate", operator, "--home", home, "--chain-id", "chain-a"}
	_, err := run(candidate...)
	require.ErrorContains(t, err, "the consensus key of the node")
	require.NoFileExists(t, filepath.Join(home, "config", bridgeSignerKeyFileName))

	consensus := privval.GenFilePV(filepath.Join(home, "config", "priv_validator_key.json"), filepath.Join(home, "state.json"))
	consensus.Key.Save()
	first, err := run(candidate...)
	require.NoError(t, err)
	key, err := os.ReadFile(filepath.Join(home, "config", bridgeSignerKeyFileName))
	require.NoError(t, err)
	require.NotContains(t, string(first), string(bytes.TrimSpace(key)), "the key is not printed")
	again, err := run(candidate...)
	require.NoError(t, err)
	require.Equal(t, first, again, "the key is kept")

	file, paper := filepath.Join(home, "candidate.json"), filepath.Join(home, "about.md")
	require.NoError(t, os.WriteFile(file, first, 0o600))
	require.NoError(t, os.WriteFile(paper, []byte("who runs it"), 0o600))
	content := func(raw []byte) (string, sdk.Msg) {
		var proposal struct {
			Messages []json.RawMessage `json:"messages"`
			Deposit  string            `json:"deposit"`
		}
		require.NoError(t, json.Unmarshal(raw, &proposal))
		require.Len(t, proposal.Messages, 1)
		config := testutil.MakeTestEncodingConfig(gov.AppModuleBasic{})
		hubtypes.RegisterInterfaces(config.InterfaceRegistry)
		var message sdk.Msg
		require.NoError(t, config.Codec.UnmarshalInterfaceJSON(proposal.Messages[0], &message))
		return proposal.Deposit, message
	}
	add := []string{"add", file, "--disclosure", paper, "--proposal-id", "4", "--deposit", "5uusdc"}
	raw, err := run(append(add, "--chain-id", "chain-a")...)
	require.NoError(t, err)
	deposit, message := content(raw)
	require.Equal(t, "5uusdc", deposit)
	legacy, err := govv1.LegacyContentFromMessage(message.(*govv1.MsgExecLegacyContent))
	require.NoError(t, err)
	mint := legacy.(*hubtypes.MintBondV1)
	digest := sha256.Sum256([]byte("who runs it"))
	require.Equal(t, uint64(4), mint.ProposalId)
	require.Equal(t, operator, mint.TargetOperator)
	require.Equal(t, consensus.Key.PubKey.Bytes(), mint.ConsensusPubkey)
	require.Equal(t, digest[:], mint.DisclosureDigest)

	_, err = run(append(add, "--chain-id", "chain-b")...)
	require.ErrorContains(t, err, `signed for chain "chain-a"`)
	other := bytes.Replace(first, []byte(operator), []byte(sdk.AccAddress(bytes.Repeat([]byte{8}, 20)).String()), 1)
	require.NoError(t, os.WriteFile(file, other, 0o600))
	_, err = run(append(add, "--chain-id", "chain-a")...)
	require.ErrorContains(t, err, "bridge signer PoP", "a file changed on the way is refused")

	raw, err = run("remove", operator, "--proposal-id", "5", "--deposit", "5uusdc", "--chain-id", "chain-a")
	require.NoError(t, err)
	_, message = content(raw)
	legacy, err = govv1.LegacyContentFromMessage(message.(*govv1.MsgExecLegacyContent))
	require.NoError(t, err)
	require.Equal(t, &hubtypes.BurnBondV1{ProposalId: 5, TargetOperator: operator}, legacy)
}

// The number of the next proposal is the counter of the chain, not the last proposal of the
// list: a deleted one leaves a gap.
func TestNextProposalID(t *testing.T) {
	c := bootV1Chain(t)
	c.run(1)
	next := func() uint64 {
		id, err := nextProposalID(c.ctx().KVStore(c.app.GetKey(govtypes.StoreKey)).Get(govtypes.ProposalIDKey.Bytes()))
		require.NoError(t, err)
		return id
	}
	submit := func() uint64 {
		proposal, err := c.app.GovKeeper.SubmitProposal(c.ctx(), nil, "", "t", "s", sdk.MustAccAddressFromBech32(c.users[0].address), false)
		require.NoError(t, err)
		return proposal.Id
	}
	require.Equal(t, next(), submit())
	last := submit()
	require.NoError(t, c.app.GovKeeper.DeleteProposal(c.ctx(), last))
	require.Equal(t, last+1, next())
	require.Equal(t, last+1, submit())
	_, err := nextProposalID(nil)
	require.ErrorContains(t, err, "pass --proposal-id")
}
