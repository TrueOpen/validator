package app

import (
	"context"
	"testing"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

// noCustody answers for x/custody and x/gov while the app does not connect them.
type noCustody struct{}

func (noCustody) IsCustodyAccount(context.Context, sdk.AccAddress) (bool, error) { return false, nil }
func (noCustody) IsProposalOpen(context.Context, uint64) (bool, error)           { return false, nil }

// TestChannelStakeWithTheRealBank runs the channel messages through the
// application's router, with the guarded bank keeper it injects.
func TestChannelStakeWithTheRealBank(t *testing.T) {
	application := newTestApp(t)
	if application.StakebookKeeper.CheckVotingWiring() != nil {
		application.StakebookKeeper.SetVotingReaders(noCustody{}, noCustody{})
	}
	state, valHash := nativeTokenGenesis(t, application)
	require.NoError(t, initChain(application, state))
	commitFirstBlocks(t, application, valHash, 1)

	start := time.Unix(20_600*86_400, 0).UTC()
	at := func(elapsed time.Duration) sdk.Context {
		return application.NewContextLegacy(true, cmtproto.Header{ChainID: SimAppChainID, Height: 2, Time: start.Add(elapsed)})
	}
	run := func(ctx sdk.Context, msg sdk.Msg) error {
		_, err := application.MsgServiceRouter().Handler(msg)(ctx, msg)
		return err
	}
	raw := make([]byte, 20)
	raw[0] = 1
	owner, stakes := sdk.AccAddress(raw), authtypes.NewModuleAddress(stakebooktypes.ModuleName)
	balance := func(addr sdk.AccAddress) uint64 {
		return application.BankKeeper.GetBalance(at(0), addr, shared.NativeDenom).Amount.Uint64()
	}
	before, held := balance(owner), balance(stakes)

	deposit := &stakebooktypes.MsgDepositRealStake{
		DepositorAddress: owner.String(), Role: stakebooktypes.StakeRole_STAKE_ROLE_CHANNEL, Amount: shared.NewAmount(1_500),
	}
	require.NoError(t, run(at(0), deposit))
	require.Equal(t, before-1_500, balance(owner))
	require.Equal(t, held+1_500, balance(stakes))

	toModule := *deposit
	toModule.BeneficiaryAddress = stakes.String()
	require.ErrorIs(t, run(at(0), &toModule), stakebooktypes.ErrInvalidAddress)
	require.Equal(t, held+1_500, balance(stakes))

	require.NoError(t, run(at(0), &stakebooktypes.MsgProposePayer{ChannelAddress: owner.String(), PayerAddress: owner.String()}))
	require.NoError(t, run(at(0), &stakebooktypes.MsgAcceptPayer{ChannelAddress: owner.String(), PayerAddress: owner.String()}))
	channel, reserved, err := application.StakebookKeeper.ReserveQuota(at(0), owner.String(), 20_600, 1_000)
	require.NoError(t, err)
	require.Equal(t, owner.String(), channel)
	require.Equal(t, uint64(100), reserved)

	require.NoError(t, run(at(0), &stakebooktypes.MsgRequestUnbond{
		OwnerAddress: owner.String(), Role: stakebooktypes.StakeRole_STAKE_ROLE_CHANNEL, Amount: shared.NewAmount(1_500),
	}))
	withdraw := &stakebooktypes.MsgWithdrawUnbonded{OwnerAddress: owner.String()}
	require.NoError(t, run(at(14*24*time.Hour-time.Second), withdraw))
	require.Equal(t, before-1_500, balance(owner))
	require.NoError(t, run(at(14*24*time.Hour), withdraw))
	require.Equal(t, before, balance(owner))
	require.Equal(t, held, balance(stakes))
}
