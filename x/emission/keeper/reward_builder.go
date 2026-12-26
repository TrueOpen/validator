package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	"github.com/TrueOpen/node/x/emission/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// ProposeBuilderPayeeFor names the address that may take over a category. payee
// must be the current one; it keeps being paid until next accepts. Proposing the
// current payee withdraws the pending proposal.
func (k Keeper) ProposeBuilderPayeeFor(ctx context.Context, payee sdk.AccAddress, category types.BuilderCategory, next sdk.AccAddress) error {
	if !k.Enabled(ctx) {
		return types.ErrDisabled
	}
	row, address, err := k.builderPayee(ctx, payee, category)
	if err != nil {
		return err
	}
	if row.PayeeAddress != address {
		return types.ErrNotPayee
	}
	nextAddress, err := k.addressCodec.BytesToString(next)
	if err != nil || nextAddress == "" {
		return types.ErrInvalidRequest.Wrap("the new payee is not an address")
	}
	pending := nextAddress
	if nextAddress == address {
		pending = ""
	}
	if pending == row.PendingPayeeAddress {
		return nil
	}
	row.PendingPayeeAddress = pending
	if err := k.BuilderPayees.Set(ctx, uint32(category), row); err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventBuilderPayeeProposed{
		Category: category, PayeeAddress: row.PayeeAddress, NewPayeeAddress: nextAddress,
	})
}

// AcceptBuilderPayeeFor moves a category to the proposed address, which is next.
func (k Keeper) AcceptBuilderPayeeFor(ctx context.Context, next sdk.AccAddress, category types.BuilderCategory) error {
	if !k.Enabled(ctx) {
		return types.ErrDisabled
	}
	row, address, err := k.builderPayee(ctx, next, category)
	if err != nil {
		return err
	}
	if row.PendingPayeeAddress != address {
		return types.ErrNotPayee.Wrap("no proposal names this address")
	}
	old := row.PayeeAddress
	row.PayeeAddress, row.PendingPayeeAddress = address, ""
	if err := k.BuilderPayees.Set(ctx, uint32(category), row); err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventBuilderPayeeChanged{
		Category: category, OldPayeeAddress: old, NewPayeeAddress: address,
	})
}

func (k Keeper) builderPayee(ctx context.Context, signer sdk.AccAddress, category types.BuilderCategory) (types.BuilderPayee, string, error) {
	row, err := k.BuilderPayees.Get(ctx, uint32(category))
	if errors.Is(err, collections.ErrNotFound) {
		return row, "", types.ErrInvalidRequest.Wrapf("builder category %d is unknown", category)
	}
	if err != nil {
		return row, "", err
	}
	if len(signer) == 0 {
		return row, "", types.ErrInvalidRequest.Wrap("an address is required")
	}
	address, err := k.addressCodec.BytesToString(signer)
	return row, address, err
}

func (m *msgServer) ProposeBuilderPayee(ctx context.Context, req *types.MsgProposeBuilderPayee) (*types.MsgProposeBuilderPayeeResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	payee, err := m.k.addressCodec.StringToBytes(req.PayeeAddress)
	if err != nil {
		return nil, types.ErrInvalidRequest.Wrapf("payee_address: %v", err)
	}
	next, err := m.k.addressCodec.StringToBytes(req.NewPayeeAddress)
	if err != nil {
		return nil, types.ErrInvalidRequest.Wrapf("new_payee_address: %v", err)
	}
	if err := m.k.ProposeBuilderPayeeFor(ctx, payee, req.Category, next); err != nil {
		return nil, err
	}
	return &types.MsgProposeBuilderPayeeResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, nil
}

func (m *msgServer) AcceptBuilderPayee(ctx context.Context, req *types.MsgAcceptBuilderPayee) (*types.MsgAcceptBuilderPayeeResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	next, err := m.k.addressCodec.StringToBytes(req.NewPayeeAddress)
	if err != nil {
		return nil, types.ErrInvalidRequest.Wrapf("new_payee_address: %v", err)
	}
	if err := m.k.AcceptBuilderPayeeFor(ctx, next, req.Category); err != nil {
		return nil, err
	}
	return &types.MsgAcceptBuilderPayeeResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, nil
}

// payBuilders pays the builder part of a day out of the emission account. A
// part that cannot be delivered goes to the vault: one unusable address must
// not hold back the rewards of everybody else.
func (k Keeper) payBuilders(ctx context.Context, record types.DayRecord) error {
	for _, part := range []struct {
		category types.BuilderCategory
		amount   shared.Amount
	}{
		{types.BuilderCategory_BUILDER_CATEGORY_TEAM, record.TeamAmount},
		{types.BuilderCategory_BUILDER_CATEGORY_INVESTOR, record.InvestorAmount},
		{types.BuilderCategory_BUILDER_CATEGORY_FOUNDATION, record.FoundationAmount},
	} {
		amount, err := shared.ParseAmount(part.amount)
		if err != nil {
			return err
		}
		if amount == 0 {
			continue
		}
		if err := blockstep.Run(ctx, func(ctx context.Context) error { return k.payBuilder(ctx, record.Day, part.category, amount) }); err != nil {
			k.announceFailure(ctx, ledgerFailure{day: record.Day, step: "pay builder"}, 0, fmt.Errorf("%s goes to the vault: %w", part.category, err))
			if err := k.moveToVault(ctx, types.ModuleName, amount); err != nil {
				return err
			}
		}
	}
	return nil
}

func (k Keeper) payBuilder(ctx context.Context, day uint64, category types.BuilderCategory, amount uint64) error {
	row, err := k.BuilderPayees.Get(ctx, uint32(category))
	if err != nil {
		return err
	}
	payee, err := k.addressCodec.StringToBytes(row.PayeeAddress)
	if err != nil {
		return err
	}
	if err := k.bankKeeper.SendCoinsFromModuleToAccount(ctx, types.ModuleName, payee, ledgerCoins(amount)); err != nil {
		return err
	}
	return sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventBuilderPaid{
		Day: day, Category: category, PayeeAddress: row.PayeeAddress, Amount: shared.NewAmount(amount),
	})
}
