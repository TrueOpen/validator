package keeper

import (
	"bytes"
	"context"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

const (
	maxBlacklistReasonBytes = 256

	defaultHistoryPage = 50
	maxHistoryPage     = 200
	// maxHistoryScan bounds the rows one query reads while it looks for an
	// address. A page may therefore be short, or empty, and still have a next.
	maxHistoryScan = 5_000
)

func (m *msgServer) AllocateBootstrap(ctx context.Context, msg *types.MsgAllocateBootstrap) (*types.MsgAllocateBootstrapResponse, error) {
	operator, holder, amount, err := m.k.parseBootstrapRequest(ctx, msg.OperatorAddress, msg.Address, msg.Amount)
	if err != nil {
		return nil, err
	}
	slot, err := m.k.allocateBootstrap(ctx, operator, holder, uint32(msg.Role), amount, msg.ExpiryDay, msg.VerifiedCards)
	if err != nil {
		return nil, err
	}
	return &types.MsgAllocateBootstrapResponse{
		AllocationId: slot.AllocationId, SlotAmount: slot.Amount, Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}

func (m *msgServer) RecallBootstrap(ctx context.Context, msg *types.MsgRecallBootstrap) (*types.MsgRecallBootstrapResponse, error) {
	operator, holder, amount, err := m.k.parseBootstrapRequest(ctx, msg.OperatorAddress, msg.Address, msg.Amount)
	if err != nil {
		return nil, err
	}
	after, err := m.k.recallBootstrap(ctx, operator, holder, uint32(msg.Role), amount)
	if err != nil {
		return nil, err
	}
	return &types.MsgRecallBootstrapResponse{
		SlotAmount: shared.NewAmount(after), Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED,
	}, nil
}

func (k Keeper) parseBootstrapRequest(ctx context.Context, operator, holder string, amount shared.Amount) (sdk.AccAddress, sdk.AccAddress, uint64, error) {
	if !k.Enabled(ctx) {
		return nil, nil, 0, types.ErrDisabled
	}
	operatorBytes, err := k.addressCodec.StringToBytes(operator)
	if err != nil {
		return nil, nil, 0, types.ErrBootstrapInput.Wrapf("operator_address: %v", err)
	}
	holderBytes, err := k.addressCodec.StringToBytes(holder)
	if err != nil {
		return nil, nil, 0, types.ErrBootstrapInput.Wrapf("address: %v", err)
	}
	units, err := shared.ParseAmount(amount)
	if err != nil {
		return nil, nil, 0, types.ErrBootstrapInput.Wrap(err.Error())
	}
	return operatorBytes, holderBytes, units, nil
}

// RemoveBlacklistEntry is a governance message.
func (m *msgServer) RemoveBlacklistEntry(ctx context.Context, msg *types.MsgRemoveBlacklistEntry) (*types.MsgRemoveBlacklistEntryResponse, error) {
	if !m.k.Enabled(ctx) {
		return nil, types.ErrDisabled
	}
	signer, err := m.k.addressCodec.StringToBytes(msg.Authority)
	if err != nil || !bytes.Equal(signer, m.k.authority) {
		return nil, types.ErrInvalidAuthority
	}
	if len(msg.Reason) == 0 || len(msg.Reason) > maxBlacklistReasonBytes {
		return nil, types.ErrBootstrapInput.Wrapf("reason must have 1 to %d bytes", maxBlacklistReasonBytes)
	}
	holder, err := m.k.addressCodec.StringToBytes(msg.Address)
	if err != nil {
		return nil, types.ErrBootstrapInput.Wrapf("address: %v", err)
	}
	address, err := m.k.holderString(holder)
	if err != nil {
		return nil, err
	}
	listed, err := m.k.Blacklist.Has(ctx, address)
	if err != nil {
		return nil, err
	}
	if !listed {
		return nil, types.ErrNotBlacklisted.Wrap(address)
	}
	entry, err := m.k.Blacklist.Get(ctx, address)
	if err != nil {
		return nil, err
	}
	if err := m.k.BlacklistByFingerprint.Remove(ctx, collections.Join(entry.KeyFingerprint, address)); err != nil {
		return nil, err
	}
	if err := m.k.Blacklist.Remove(ctx, address); err != nil {
		return nil, err
	}
	if err := sdk.UnwrapSDKContext(ctx).EventManager().EmitTypedEvent(&types.EventBlacklistRemoved{Address: address, Reason: msg.Reason}); err != nil {
		return nil, err
	}
	return &types.MsgRemoveBlacklistEntryResponse{Status: shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED}, nil
}

func (q *queryServer) BootstrapSlot(ctx context.Context, req *types.QueryBootstrapSlotRequest) (*types.QueryBootstrapSlotResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	address, holder, err := q.queriedAddress(req.Address)
	if err != nil {
		return nil, err
	}
	slots, err := q.k.slotsOf(ctx, address)
	if err != nil {
		return nil, err
	}
	barred, err := q.k.isBarred(ctx, holder)
	if err != nil {
		return nil, err
	}
	return &types.QueryBootstrapSlotResponse{Slots: slots, Blacklisted: barred}, nil
}

func (q *queryServer) queriedAddress(value string) (string, sdk.AccAddress, error) {
	raw, err := q.k.addressCodec.StringToBytes(value)
	if err != nil {
		return "", nil, status.Errorf(codes.InvalidArgument, "address: %v", err)
	}
	address, err := q.k.holderString(raw)
	if err != nil {
		return "", nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return address, raw, nil
}

func (q *queryServer) BootstrapPool(ctx context.Context, _ *types.QueryBootstrapPoolRequest) (*types.QueryBootstrapPoolResponse, error) {
	pool, err := q.k.BootstrapPool.Get(ctx)
	if err != nil {
		return nil, err
	}
	return &types.QueryBootstrapPoolResponse{Pool: pool}, nil
}

func (q *queryServer) BootstrapHistory(ctx context.Context, req *types.QueryBootstrapHistoryRequest) (*types.QueryBootstrapHistoryResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	address := ""
	if req.Address != "" {
		var err error
		if address, _, err = q.queriedAddress(req.Address); err != nil {
			return nil, err
		}
	}
	limit := int(min(req.Limit, maxHistoryPage))
	if limit == 0 {
		limit = defaultHistoryPage
	}
	newest := new(collections.Range[uint64]).Descending()
	if req.StartBefore != 0 {
		newest = newest.EndExclusive(req.StartBefore)
	}
	page := &types.QueryBootstrapHistoryResponse{}
	scanned, last := 0, uint64(0)
	err := q.k.BootstrapHistory.Walk(ctx, newest, func(sequence uint64, entry types.BootstrapHistoryEntry) (bool, error) {
		if len(page.Entries) == limit || scanned == maxHistoryScan {
			page.Next = last
			return true, nil
		}
		scanned, last = scanned+1, sequence
		if address == "" || entry.Address == address {
			page.Entries = append(page.Entries, entry)
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}
