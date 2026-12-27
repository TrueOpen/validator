package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/server"
	genutiltypes "github.com/cosmos/cosmos-sdk/x/genutil/types"
	"github.com/spf13/cobra"

	"github.com/TrueOpen/node/app"
)

// checkStartVrfKey stops `noded start` on a validator without a usable VRF key.
// Export, rollback and pruning need no key and are not checked.
func checkStartVrfKey(serverCtx *server.Context) error {
	cfg, err := app.BeaconNodeConfigFromAppOptions(serverCtx.Viper)
	if err != nil {
		return err
	}
	chainID := serverCtx.Viper.GetString(flags.FlagChainID)
	if chainID == "" {
		reader, err := os.Open(serverCtx.Config.GenesisFile())
		if err != nil {
			return fmt.Errorf("read chain-id: %w", err)
		}
		defer reader.Close()
		if chainID, err = genutiltypes.ParseChainIDFromGenesis(reader); err != nil {
			return fmt.Errorf("read chain-id from %s: %w", serverCtx.Config.GenesisFile(), err)
		}
	}
	if !cfg.VrfKeyRequired {
		if _, err := os.Stat(filepath.Join(serverCtx.Config.RootDir, "config", app.VrfKeyFileName)); err != nil {
			serverCtx.Logger.Warn("starting without a VRF key because vrf-key-required = false. "+
				"This is right for a node that never proposes. Every block a validator proposes without the key is rejected", "error", err.Error())
		}
	}
	return app.CheckVrfKeyForStart(chainID, serverCtx.Config.RootDir, cfg.VrfKeyRequired)
}

// warnMempoolConfig names the settings under which a validator's blocks do not put
// the protocol messages first while the transaction policy is on.
func warnMempoolConfig(serverCtx *server.Context) {
	if !serverCtx.Config.Mempool.Recheck {
		serverCtx.Logger.Warn("mempool.recheck = false in config.toml. A validator needs true: its mempool limits and the order of its blocks rely on it")
	}
	if maxTxs := serverCtx.Viper.GetInt(server.FlagMempoolMaxTxs); maxTxs >= 0 {
		serverCtx.Logger.Warn("mempool.max-txs in app.toml is not -1. A validator needs -1: with max-txs >= 0 the node runs a priority mempool and votes against every block that carries a beacon; once such nodes hold more than a third of the voting power the chain stops", "max-txs", maxTxs)
	}
}

// addMainnetGenesisCheck makes `genesis validate` also run CheckGenesisChainName
// and CheckMainnetGenesis,
// so an operator finds a development leftover before the chain is started.
func addMainnetGenesisCheck(genesisCmd *cobra.Command) {
	for _, validate := range genesisCmd.Commands() {
		if validate.Name() != "validate" {
			continue
		}
		moduleChecks := validate.RunE
		validate.RunE = func(cmd *cobra.Command, args []string) error {
			path := server.GetServerContextFromCmd(cmd).Config.GenesisFile()
			if len(args) > 0 {
				path = args[0]
			}
			genesis, err := genutiltypes.AppGenesisFromFile(path)
			if err != nil {
				return err
			}
			if err := app.CheckGenesisChainName(genesis.ChainID); err != nil {
				return err
			}
			cdc := client.GetClientContextFromCmd(cmd).Codec
			if err := app.CheckMainnetGenesis(cdc, genesis.ChainID, genesis.InitialHeight, genesis.AppState); err != nil {
				return err
			}
			if app.SkipsMainnetGenesisCheck(genesis.ChainID, genesis.InitialHeight, genesis.AppState) {
				cmd.PrintErrf("note: this genesis starts at height %d without genesis transactions, so it was taken for an export "+
					"and not checked for development addresses. Do not use it for a new chain.\n", genesis.InitialHeight)
			}
			return moduleChecks(cmd, args)
		}
		return
	}
	panic("genesis validate command not found")
}
