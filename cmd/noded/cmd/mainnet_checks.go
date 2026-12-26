package cmd

import (
	"fmt"
	"os"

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
	return app.CheckVrfKeyForStart(chainID, serverCtx.Config.RootDir, cfg.VrfKeyRequired)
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
			return moduleChecks(cmd, args)
		}
		return
	}
	panic("genesis validate command not found")
}
