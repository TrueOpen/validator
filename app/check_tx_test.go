package app

import (
	"testing"

	"cosmossdk.io/log"
	sdkmath "cosmossdk.io/math"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/mempool"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	servertypes "github.com/cosmos/cosmos-sdk/server/types"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// cappedBlockGas stands for any block.max_gas other than -1.
const cappedBlockGas = int64(200_000_000)

// TestCheckTxBetweenRestartAndFirstBlock restarts a node on a chain that has
// blocks and sends a transaction before the restarted node has committed one.
func TestCheckTxBetweenRestartAndFirstBlock(t *testing.T) {
	db := dbm.NewMemDB()
	t.Cleanup(func() { _ = db.Close() })
	boot := func() *App {
		return New(log.NewNopLogger(), db, nil, true, smokeAppOptions(), baseapp.SetChainID(SimAppChainID))
	}
	application := boot()

	valSet, err := simtestutil.CreateRandomValidatorSet()
	require.NoError(t, err)
	first, second := newFeeExemptKey(0x61), newFeeExemptKey(0x62)
	accounts := []authtypes.GenesisAccount{
		authtypes.NewBaseAccount(first.addr, first.priv.PubKey(), 0, 0),
		authtypes.NewBaseAccount(second.addr, second.priv.PubKey(), 1, 0),
	}
	coins := sdk.NewCoins(sdk.NewCoin(sdk.DefaultBondDenom, sdkmath.NewInt(100_000_000_000_000)))
	genesis, err := simtestutil.GenesisStateWithValSet(application.AppCodec(), application.DefaultGenesis(), valSet, accounts,
		banktypes.Balance{Address: first.addr.String(), Coins: coins},
		banktypes.Balance{Address: second.addr.String(), Coins: coins})
	require.NoError(t, err)
	raw, err := cmtjson.MarshalIndent(genesis, "", " ")
	require.NoError(t, err)
	initChainAndCommit(t, application, raw, valSet.Hash())

	const gas = uint64(300_000)
	send := func(from, to feeExemptKey) *abci.RequestCheckTx {
		tx := signFeeExemptTx(t, application, upgradeCtx(application), from, nil, gas,
			&banktypes.MsgSend{FromAddress: from.addr.String(), ToAddress: to.addr.String(), Amount: sdk.NewCoins(sdk.NewInt64Coin(sdk.DefaultBondDenom, 1))})
		txBytes, err := application.TxConfig().TxEncoder()(tx)
		require.NoError(t, err)
		return &abci.RequestCheckTx{Tx: txBytes, Type: abci.CheckTxType_New}
	}
	numberZero, numberOne := send(first, second), send(second, first)
	// CometBFT keeps a transaction only when this passes; the broadcast RPC
	// returns the CheckTx code either way.
	keep := mempool.PostCheckMaxGas(cappedBlockGas)

	restarted := boot()
	require.Positive(t, restarted.LastBlockHeight())

	// What BaseApp answers here, and why it must not reach the client. If an
	// SDK upgrade changes this, the CheckTx wrapper can go.
	unguarded, err := restarted.BaseApp.CheckTx(numberZero)
	require.NoError(t, err)
	require.Equal(t, abci.CodeTypeOK, unguarded.Code, unguarded.Log)
	require.Equal(t, int64(-1), unguarded.GasWanted)
	require.Error(t, keep(numberZero.Tx, unguarded))
	unguarded, err = restarted.BaseApp.CheckTx(numberOne)
	require.NoError(t, err)
	require.Equal(t, sdkerrors.ErrUnauthorized.ABCICode(), unguarded.Code, unguarded.Log)

	// Through the interface the server uses: refused with a retryable code.
	// A fresh restart, because the calls above used the check state.
	restarted = boot()
	var node servertypes.Application = restarted
	for _, check := range []*abci.RequestCheckTx{numberZero, numberOne} {
		refused, err := node.CheckTx(check)
		require.NoError(t, err)
		require.Equal(t, sdkerrors.ErrMempoolIsFull.ABCICode(), refused.Code)
		require.Equal(t, sdkerrors.ErrMempoolIsFull.Codespace(), refused.Codespace)
		require.Contains(t, refused.Log, "just started")
	}

	// After the first block the same bytes are taken, with the gas they ask for.
	require.NoError(t, finalizeNext(restarted, valSet.Hash()))
	_, err = restarted.Commit()
	require.NoError(t, err)
	for _, check := range []*abci.RequestCheckTx{numberZero, numberOne} {
		taken, err := node.CheckTx(check)
		require.NoError(t, err)
		require.Equal(t, abci.CodeTypeOK, taken.Code, taken.Log)
		require.Equal(t, int64(gas), taken.GasWanted)
		require.NoError(t, keep(check.Tx, taken))
	}
}

// TestCheckTxAfterGenesis: InitChain gives the check state the initial height,
// so a new chain takes transactions before its first block.
func TestCheckTxAfterGenesis(t *testing.T) {
	db := dbm.NewMemDB()
	t.Cleanup(func() { _ = db.Close() })
	application := New(log.NewNopLogger(), db, nil, true, smokeAppOptions(), baseapp.SetChainID(SimAppChainID))
	valSet, err := simtestutil.CreateRandomValidatorSet()
	require.NoError(t, err)
	priv := secp256k1.GenPrivKey()
	account := authtypes.NewBaseAccount(priv.PubKey().Address().Bytes(), priv.PubKey(), 0, 0)
	genesis, err := simtestutil.GenesisStateWithValSet(application.AppCodec(), application.DefaultGenesis(), valSet, []authtypes.GenesisAccount{account},
		banktypes.Balance{Address: account.GetAddress().String(), Coins: sdk.NewCoins(sdk.NewCoin(sdk.DefaultBondDenom, sdkmath.NewInt(100_000_000_000_000)))})
	require.NoError(t, err)
	raw, err := cmtjson.MarshalIndent(genesis, "", " ")
	require.NoError(t, err)
	_, err = application.InitChain(&abci.RequestInitChain{ChainId: SimAppChainID, InitialHeight: 1,
		ConsensusParams: simtestutil.DefaultConsensusParams, AppStateBytes: raw})
	require.NoError(t, err)

	// Undecodable bytes: the answer is the decoder's, not the start-up refusal.
	res, err := application.CheckTx(&abci.RequestCheckTx{Tx: []byte("not a transaction"), Type: abci.CheckTxType_New})
	require.NoError(t, err)
	require.Equal(t, sdkerrors.ErrTxDecode.ABCICode(), res.Code)
}
