package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"github.com/cosmos/gogoproto/proto"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

type msgServer struct {
	types.UnimplementedMsgServer
	k Keeper
}

func NewMsgServerImpl(k Keeper) types.MsgServer { return &msgServer{k: k} }

// Burn goes on while mints are stopped: a holder can always ask for a payment.
func (m *msgServer) Burn(ctx context.Context, msg *types.MsgBurn) (*types.MsgBurnResponse, error) {
	k := m.k
	if err := k.checkNoBridge(ctx); err != nil {
		return nil, err
	}
	from, err := types.ParseAddress("burner_address", msg.BurnerAddress)
	if err != nil {
		return nil, types.ErrInvalidBurn.Wrap(err.Error())
	}
	if err := types.ValidateWithdrawalReference(msg.WithdrawalReference); err != nil {
		return nil, types.ErrInvalidBurn.Wrap(err.Error())
	}
	amount, err := shared.ParseAmount(msg.Amount)
	if err != nil {
		return nil, types.ErrInvalidBurn.Wrap(err.Error())
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	least, err := shared.ParseAmount(params.MinBurnAmount)
	if err != nil {
		return nil, err
	}
	if least = max(least, 1); amount < least {
		return nil, types.ErrInvalidBurn.Wrapf("amount must be at least %d", least)
	}
	used, err := k.BurnByWithdrawal.Has(ctx, collections.Join(msg.BurnerAddress, msg.WithdrawalReference))
	if err != nil {
		return nil, err
	}
	if used {
		return nil, types.ErrWithdrawalUsed.Wrap(msg.WithdrawalReference)
	}

	coins := k.coins(ctx, amount)
	if err := k.deps.Bank.SendCoinsFromAccountToModule(ctx, from, types.ModuleName, coins); err != nil {
		return nil, err
	}
	if err := k.deps.Bank.BurnCoins(ctx, types.ModuleName, coins); err != nil {
		return nil, err
	}
	totals, err := k.Totals.Get(ctx)
	if err != nil {
		return nil, err
	}
	if totals.Burned, err = types.Add(totals.Burned, amount); err != nil {
		return nil, err
	}
	totals.BurnCount++
	if err := k.Totals.Set(ctx, totals); err != nil {
		return nil, err
	}
	seconds, err := now(ctx)
	if err != nil {
		return nil, err
	}
	burn := types.BurnRecord{
		Sequence: totals.BurnCount, BurnerAddress: msg.BurnerAddress, Amount: shared.NewAmount(amount),
		WithdrawalReference: msg.WithdrawalReference, Height: height(ctx), Time: seconds,
	}
	if err := k.storeBurn(ctx, burn); err != nil {
		return nil, err
	}
	if err := k.CheckSupply(ctx); err != nil {
		return nil, err
	}
	return &types.MsgBurnResponse{Sequence: burn.Sequence}, emit(ctx, &types.EventBurned{Burn: burn})
}

func emit(ctx context.Context, event proto.Message) error {
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(event)
}
