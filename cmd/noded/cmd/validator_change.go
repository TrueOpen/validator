package cmd

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"cosmossdk.io/collections"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/privval"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/spf13/cobra"

	"github.com/TrueOpen/node/app"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
)

const bridgeSignerKeyFileName = "bridge_signer_key.hex"

// validatorCandidate is what the operator of a new validator hands to whoever submits
// the proposal. All of it is public.
type validatorCandidate struct {
	ChainID          string `json:"chain_id"`
	OperatorAddress  string `json:"operator_address"`
	ConsensusPubkey  []byte `json:"consensus_pubkey"`
	BridgeSigner     string `json:"bridge_signer_address"`
	BridgeSignerPoP  string `json:"bridge_signer_pop"`
	bridgeSignerRaw  []byte
	bridgeSignerSign []byte
}

func newValidatorChangeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "validator-change",
		Short: "Prepare a proposal that adds or removes one validator",
		Long: "Prepare a governance proposal that adds or removes one validator of a running chain.\n\n" +
			"  candidate   on the machine of the new validator: print its public data\n" +
			"  add         turn that data into a proposal file\n" +
			"  remove      write the proposal file that removes a validator\n\n" +
			"Send the file with `noded tx gov submit-proposal`. The steps before and after are in\n" +
			"docs/runbooks/validator_change.md.",
		SuggestionsMinimumDistance: 2,
		RunE:                       client.ValidateCmd,
	}
	cmd.AddCommand(newValidatorCandidateCmd(), newValidatorAddCmd(), newValidatorRemoveCmd())
	return cmd
}

func newValidatorCandidateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "candidate [operator-address]",
		Short: "Print the public data of a new validator",
		Long: "Print the public data of a new validator: its consensus public key, and the address of its\n" +
			"bridge signer with a signature that proves the key is there. The chain asks for a bridge signer\n" +
			"even where it has no bridge.\n\n" +
			"The bridge signer key is <home>/config/" + bridgeSignerKeyFileName + ". It is generated when there is none,\n" +
			"never overwritten and never printed. Keep a backup of it with the other keys.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			home, err := cmd.Flags().GetString(flags.FlagHome)
			if err != nil {
				return err
			}
			chainID, err := cmd.Flags().GetString(flags.FlagChainID)
			if err != nil {
				return err
			}
			candidate, err := makeValidatorCandidate(home, chainID, args[0])
			if err != nil {
				return err
			}
			return printJSON(cmd, candidate)
		},
	}
	cmd.Flags().String(flags.FlagHome, app.DefaultNodeHome, "The node home directory")
	cmd.Flags().String(flags.FlagChainID, "", "The chain the validator joins")
	_ = cmd.MarkFlagRequired(flags.FlagChainID)
	return cmd
}

func makeValidatorCandidate(home, chainID, operator string) (validatorCandidate, error) {
	keyFile := filepath.Join(home, "config", "priv_validator_key.json")
	if _, err := os.Stat(keyFile); err != nil {
		return validatorCandidate{}, fmt.Errorf("the consensus key of the node: %w", err)
	}
	// An empty state: the key is only read, nothing is signed.
	pubkey, ok := privval.LoadFilePVEmptyState(keyFile, "").Key.PubKey.(ed25519.PubKey)
	if !ok {
		return validatorCandidate{}, fmt.Errorf("the consensus key must be ed25519")
	}
	path := filepath.Join(home, "config", bridgeSignerKeyFileName)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		fresh, err := ethcrypto.GenerateKey()
		if err != nil {
			return validatorCandidate{}, err
		}
		if err := writeNewFile(path, hex.EncodeToString(ethcrypto.FromECDSA(fresh))+"\n"); err != nil {
			return validatorCandidate{}, err
		}
	} else if err != nil {
		return validatorCandidate{}, err
	}
	key, err := ethcrypto.LoadECDSA(path)
	if err != nil {
		return validatorCandidate{}, fmt.Errorf("read %s: %w", path, err)
	}
	signer := ethcrypto.PubkeyToAddress(key.PublicKey).Bytes()
	digest, err := hubtypes.BridgeSignerPoPDigest(chainID, operator, signer, 1)
	if err != nil {
		return validatorCandidate{}, err
	}
	pop, err := ethcrypto.Sign(digest[:], key)
	if err != nil {
		return validatorCandidate{}, err
	}
	pop[64] += 27
	return validatorCandidate{
		ChainID: chainID, OperatorAddress: operator, ConsensusPubkey: pubkey.Bytes(),
		BridgeSigner: hex.EncodeToString(signer), BridgeSignerPoP: hex.EncodeToString(pop),
	}, nil
}

// writeNewFile never replaces a file, and leaves none when it fails.
func writeNewFile(path, content string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err = file.WriteString(content); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(path)) // half a key must not look like a key
	}
	return nil
}

func readValidatorCandidate(path string) (validatorCandidate, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return validatorCandidate{}, err
	}
	var candidate validatorCandidate
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&candidate); err != nil {
		return validatorCandidate{}, fmt.Errorf("read %s: %w", path, err)
	}
	if candidate.bridgeSignerRaw, err = hex.DecodeString(candidate.BridgeSigner); err != nil {
		return validatorCandidate{}, fmt.Errorf("bridge_signer_address: %w", err)
	}
	if candidate.bridgeSignerSign, err = hex.DecodeString(candidate.BridgeSignerPoP); err != nil {
		return validatorCandidate{}, fmt.Errorf("bridge_signer_pop: %w", err)
	}
	return candidate, nil
}

func newValidatorAddCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "add [candidate.json]",
		Short: "Write the proposal that adds a validator",
		Long: "Write the proposal that adds the validator of candidate.json, after checking the file the way the\n" +
			"chain will. --disclosure is the document about the candidate that the voters read; the proposal\n" +
			"carries its SHA-256.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			candidate, err := readValidatorCandidate(args[0])
			if err != nil {
				return err
			}
			path, err := cmd.Flags().GetString("disclosure")
			if err != nil {
				return err
			}
			disclosure, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if len(disclosure) == 0 {
				return fmt.Errorf("%s is empty", path)
			}
			digest := sha256.Sum256(disclosure)
			return writeValidatorProposal(cmd, "Add validator "+candidate.OperatorAddress, func(chainID string, id uint64) (govv1beta1.Content, error) {
				if candidate.ChainID != chainID {
					return nil, fmt.Errorf("the candidate signed for chain %q, not %q", candidate.ChainID, chainID)
				}
				mint := &hubtypes.MintBondV1{
					ProposalId: id, TargetOperator: candidate.OperatorAddress, ConsensusPubkey: candidate.ConsensusPubkey, DisclosureDigest: digest[:],
					BridgeSignerAddressRaw20: candidate.bridgeSignerRaw, BridgeSignerPopSignature: candidate.bridgeSignerSign,
				}
				if _, err := hubtypes.MintBondActionDigest(chainID, *mint); err != nil {
					return nil, err
				}
				return mint, hubtypes.VerifyBridgeSignerPoP(chainID, mint.TargetOperator, mint.BridgeSignerAddressRaw20, mint.BridgeSignerPopSignature, 1)
			})
		},
	}
	cmd.Flags().String("disclosure", "", "The document about the candidate")
	_ = cmd.MarkFlagRequired("disclosure")
	addValidatorProposalFlags(cmd)
	return cmd
}

func newValidatorRemoveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remove [operator-address]",
		Short: "Write the proposal that removes a validator",
		Long: "Write the proposal that removes a validator. Its whole stake is destroyed and its consensus key can\n" +
			"never be used again on this chain. The chain refuses to go below three validators.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return writeValidatorProposal(cmd, "Remove validator "+args[0], func(chainID string, id uint64) (govv1beta1.Content, error) {
				burn := &hubtypes.BurnBondV1{ProposalId: id, TargetOperator: args[0]}
				_, err := hubtypes.BurnBondActionDigest(chainID, *burn)
				return burn, err
			})
		},
	}
	addValidatorProposalFlags(cmd)
	return cmd
}

func addValidatorProposalFlags(cmd *cobra.Command) {
	flags.AddQueryFlagsToCmd(cmd)
	cmd.Flags().String(flags.FlagChainID, "", "The chain of the proposal")
	cmd.Flags().Uint64("proposal-id", 0, "The number the proposal will get; 0 asks the node for the next one")
	cmd.Flags().String("deposit", "", "The deposit; empty asks the node for the minimum")
	cmd.Flags().String("summary", "", "The summary the voters see; empty repeats the title")
	_ = cmd.MarkFlagRequired(flags.FlagChainID)
}

// writeValidatorProposal prints the file that `tx gov submit-proposal` reads.
func writeValidatorProposal(cmd *cobra.Command, title string, content func(chainID string, id uint64) (govv1beta1.Content, error)) error {
	clientCtx, err := client.GetClientQueryContext(cmd)
	if err != nil {
		return err
	}
	id, err := cmd.Flags().GetUint64("proposal-id")
	if err != nil {
		return err
	}
	deposit, err := cmd.Flags().GetString("deposit")
	if err != nil {
		return err
	}
	summary, err := cmd.Flags().GetString("summary")
	if err != nil {
		return err
	}
	node := govv1.NewQueryClient(clientCtx)
	if id == 0 {
		// Read the counter itself: a proposal that was cancelled or got no deposit is
		// deleted, so the last one in the list can be behind it.
		raw, _, err := clientCtx.QueryStore(govtypes.ProposalIDKey.Bytes(), govtypes.StoreKey)
		if err != nil {
			return fmt.Errorf("ask the node for the next proposal number: %w", err)
		}
		if id, err = nextProposalID(raw); err != nil {
			return err
		}
	}
	if deposit == "" {
		params, err := node.Params(cmd.Context(), &govv1.QueryParamsRequest{ParamsType: govv1.ParamDeposit})
		if err != nil {
			return fmt.Errorf("ask the node for the minimum deposit: %w", err)
		}
		deposit = sdk.Coins(params.Params.MinDeposit).String()
	}
	if coins, err := sdk.ParseCoinsNormalized(deposit); err != nil || !coins.IsAllPositive() {
		return fmt.Errorf("--deposit %q is not an amount", deposit)
	}
	action, err := content(clientCtx.ChainID, id)
	if err != nil {
		return err
	}
	if summary == "" {
		summary = title
	}
	file, err := validatorProposalFile(clientCtx.Codec, action, deposit, title, summary)
	if err != nil {
		return err
	}
	cmd.PrintErrf("This file is for proposal %d. If another proposal takes that number first, the chain refuses it: run the command again.\n", id)
	return printJSON(cmd, file)
}

func nextProposalID(raw []byte) (uint64, error) {
	id, err := collections.Uint64Value.Decode(raw)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("the node gave no next proposal number; pass --proposal-id")
	}
	return id, nil
}

func validatorProposalFile(cdc codec.Codec, content govv1beta1.Content, deposit, title, summary string) (map[string]any, error) {
	message, err := govv1.NewLegacyContent(content, authtypes.NewModuleAddress(govtypes.ModuleName).String())
	if err != nil {
		return nil, err
	}
	raw, err := cdc.MarshalInterfaceJSON(message)
	if err != nil {
		return nil, err
	}
	return map[string]any{"messages": []json.RawMessage{raw}, "metadata": "", "deposit": deposit, "title": title, "summary": summary}, nil
}

func printJSON(cmd *cobra.Command, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), string(raw))
	return err
}
