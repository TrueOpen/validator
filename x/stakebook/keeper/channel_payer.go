package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/stakebook/types"
)

// A payer has one channel in force on any UTC day. A payer without a channel
// gets one at once; every other change, leaving included, waits for the next
// day, so moving a payer never gives it two quotas on one day.

func (k Keeper) payerBinding(ctx context.Context, payer string) (binding types.PayerBinding, found bool, err error) {
	binding, err = k.PayerBindings.Get(ctx, payer)
	if errors.Is(err, collections.ErrNotFound) {
		return types.PayerBinding{}, false, nil
	}
	return binding, err == nil, err
}

// channelInForce is the channel whose quota the payer uses on day.
func channelInForce(binding types.PayerBinding, day uint64) string {
	if day < binding.EffectiveDay {
		return binding.PreviousChannelAddress
	}
	return binding.ChannelAddress
}

func (k Keeper) checkPayerPair(channel, payer string) error {
	if _, err := k.address("channel_address", channel); err != nil {
		return err
	}
	_, err := k.address("payer_address", payer)
	return err
}

// ProposePayer records a channel's offer. It lasts until it is accepted or
// withdrawn.
func (m *msgServer) ProposePayer(ctx context.Context, req *types.MsgProposePayer) (*types.MsgProposePayerResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	if err := m.k.checkPayerPair(req.ChannelAddress, req.PayerAddress); err != nil {
		return nil, err
	}
	binding, bound, err := m.k.payerBinding(ctx, req.PayerAddress)
	if err != nil {
		return nil, err
	}
	offered, err := m.k.PayerProposals.Has(ctx, collections.Join(req.ChannelAddress, req.PayerAddress))
	if err != nil {
		return nil, err
	}
	if offered || (bound && binding.ChannelAddress == req.ChannelAddress) {
		return &types.MsgProposePayerResponse{Status: noop}, nil
	}
	if err := m.k.setOffer(ctx, types.PayerProposal{
		ChannelAddress: req.ChannelAddress, PayerAddress: req.PayerAddress,
		ProposedHeight: uint64(sdk.UnwrapSDKContext(ctx).BlockHeight()),
	}); err != nil {
		return nil, err
	}
	if err := emit(ctx, &types.EventPayerProposed{ChannelAddress: req.ChannelAddress, PayerAddress: req.PayerAddress}); err != nil {
		return nil, err
	}
	return &types.MsgProposePayerResponse{Status: applied}, nil
}

// AcceptPayer takes one offer. Offers of other channels stay open.
func (m *msgServer) AcceptPayer(ctx context.Context, req *types.MsgAcceptPayer) (*types.MsgAcceptPayerResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	if err := m.k.checkPayerPair(req.ChannelAddress, req.PayerAddress); err != nil {
		return nil, err
	}
	today, err := utcDay(ctx)
	if err != nil {
		return nil, err
	}
	binding, bound, err := m.k.payerBinding(ctx, req.PayerAddress)
	if err != nil {
		return nil, err
	}
	offered, err := m.k.PayerProposals.Has(ctx, collections.Join(req.ChannelAddress, req.PayerAddress))
	if err != nil {
		return nil, err
	}
	if !offered {
		if bound && binding.ChannelAddress == req.ChannelAddress {
			return &types.MsgAcceptPayerResponse{EffectiveDay: binding.EffectiveDay, Status: noop}, nil
		}
		return nil, types.ErrNoPayerOffer
	}
	next := types.PayerBinding{PayerAddress: req.PayerAddress, ChannelAddress: req.ChannelAddress, EffectiveDay: today}
	if current := channelInForce(binding, today); current != "" && current != req.ChannelAddress {
		next.EffectiveDay, next.PreviousChannelAddress = today+1, current
	}
	if err := m.k.setBinding(ctx, next); err != nil {
		return nil, err
	}
	if err := m.k.removeOffer(ctx, req.ChannelAddress, req.PayerAddress); err != nil {
		return nil, err
	}
	if err := emit(ctx, &types.EventPayerBound{
		ChannelAddress: req.ChannelAddress, PayerAddress: req.PayerAddress, EffectiveDay: next.EffectiveDay,
	}); err != nil {
		return nil, err
	}
	return &types.MsgAcceptPayerResponse{EffectiveDay: next.EffectiveDay, Status: applied}, nil
}

// UnbindPayer ends the binding and the offer between one payer and one channel.
// The binding ends with the day. A payer that gives up a change that has not
// taken effect does not return to the channel it was leaving: that channel may
// have ended the binding itself.
func (m *msgServer) UnbindPayer(ctx context.Context, req *types.MsgUnbindPayer) (*types.MsgUnbindPayerResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	if _, err := m.k.address("sender_address", req.SenderAddress); err != nil {
		return nil, err
	}
	if err := m.k.checkPayerPair(req.ChannelAddress, req.PayerAddress); err != nil {
		return nil, err
	}
	if req.SenderAddress != req.PayerAddress && req.SenderAddress != req.ChannelAddress {
		return nil, types.ErrPayerUnauthorized
	}
	today, err := utcDay(ctx)
	if err != nil {
		return nil, err
	}
	binding, bound, err := m.k.payerBinding(ctx, req.PayerAddress)
	if err != nil {
		return nil, err
	}
	offered, err := m.k.PayerProposals.Has(ctx, collections.Join(req.ChannelAddress, req.PayerAddress))
	if err != nil {
		return nil, err
	}
	bound = bound && binding.ChannelAddress == req.ChannelAddress
	if !offered && !bound {
		if binding.PreviousChannelAddress == req.ChannelAddress && today < binding.EffectiveDay {
			// Already leaving at the end of the day.
			return &types.MsgUnbindPayerResponse{Status: noop}, nil
		}
		return nil, types.ErrPayerNotBound
	}
	if offered {
		if err := m.k.removeOffer(ctx, req.ChannelAddress, req.PayerAddress); err != nil {
			return nil, err
		}
	}
	if bound {
		if current := channelInForce(binding, today); current == "" {
			err = m.k.removeBinding(ctx, req.PayerAddress)
		} else {
			err = m.k.setBinding(ctx, types.PayerBinding{
				PayerAddress: req.PayerAddress, EffectiveDay: today + 1, PreviousChannelAddress: current,
			})
		}
		if err != nil {
			return nil, err
		}
	}
	if err := emit(ctx, &types.EventPayerUnbound{ChannelAddress: req.ChannelAddress, PayerAddress: req.PayerAddress}); err != nil {
		return nil, err
	}
	return &types.MsgUnbindPayerResponse{Status: applied}, nil
}
