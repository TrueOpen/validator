package keeper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// maxTreasurySpendsPerEpoch bounds the records one payment reads back to total
// the epoch.
const maxTreasurySpendsPerEpoch = 1024

func (m *msgServer) TreasurySpend(ctx context.Context, req *types.MsgTreasurySpend) (*types.MsgTreasurySpendResponse, error) {
	economics, err := m.k.requireEconomics(ctx)
	if err != nil {
		return nil, err
	}
	if err := m.k.assertAuthority(req.GetAuthority()); err != nil {
		return nil, err
	}
	recipient, recipientAddress, err := m.k.requireCanonicalAddress("recipient_address", req.RecipientAddress)
	if err != nil {
		return nil, err
	}
	treasuryAddress := authtypes.NewModuleAddress(types.TreasuryModuleName)
	if bytes.Equal(recipient, treasuryAddress) {
		return nil, types.ErrInvalidTreasurySpend.Wrap("the treasury cannot pay itself")
	}
	amount, err := shared.ParseAmount(req.Amount)
	if err != nil || amount == 0 {
		return nil, types.ErrInvalidTreasurySpend.Wrap("amount must be a positive canonical Amount")
	}
	if !types.IsTreasuryPurposeCode(req.PurposeCode) {
		return nil, types.ErrInvalidTreasurySpend.Wrap("purpose_code is not in the closed set")
	}
	if len(req.Memo) == 0 || len(req.Memo) > types.MaxTreasurySpendMemoBytes || !utf8.ValidString(req.Memo) {
		return nil, types.ErrInvalidTreasurySpend.Wrapf("memo must be 1 to %d bytes of UTF-8", types.MaxTreasurySpendMemoBytes)
	}

	cacheCtx, commit := sdk.UnwrapSDKContext(ctx).CacheContext()
	cache := sdk.WrapSDKContext(cacheCtx)
	height := sdkContextHeight(cacheCtx)
	params, err := m.k.Params.Get(cache)
	if err != nil {
		return nil, err
	}
	if err := m.k.checkTreasuryEpochLimits(cache, params, recipientAddress, amount, height); err != nil {
		return nil, err
	}
	year, spent, err := m.k.treasurySpentThisYear(cache)
	if err != nil {
		return nil, err
	}
	annualCap, err := shared.ParseAmount(economics.TreasuryAnnualSpendCap)
	if err != nil {
		return nil, err
	}
	if spent, err = checkedAdd(spent, amount); err != nil || spent > annualCap {
		return nil, types.ErrTreasurySpendLimit.Wrapf("the payment exceeds the cap of %d for spend year %d", annualCap, year)
	}
	treasury, err := m.k.getOrInitTreasuryState(cache)
	if err != nil {
		return nil, err
	}
	balance, err := shared.ParseAmount(treasury.Balance)
	if err != nil {
		return nil, err
	}
	if err := m.k.EnsureTreasuryCustodyInvariant(cache); err != nil {
		return nil, err
	}
	if balance < amount {
		return nil, types.ErrInvalidTreasurySpend.Wrapf("the treasury holds %d, below the payment of %d", balance, amount)
	}
	if treasury.TreasuryVersion == math.MaxUint64 {
		return nil, fmt.Errorf("treasury version overflow")
	}
	treasury.Balance = shared.NewAmount(balance - amount)
	treasury.TreasuryVersion++
	sequence, err := m.k.nextTreasurySpendSequence(cache)
	if err != nil {
		return nil, err
	}
	next, err := checkedAdd(sequence, 1)
	if err != nil {
		return nil, err
	}
	record := types.TreasurySpendRecordState{
		Sequence: sequence, RecipientAddress: recipientAddress, Amount: shared.NewAmount(amount), PurposeCode: req.PurposeCode,
		Memo: req.Memo, SpendYear: year, ExecutedHeight: height, TreasuryVersionAfter: treasury.TreasuryVersion,
	}
	if err := errors.Join(
		m.k.Treasury.Set(cache, treasury),
		m.k.EconTreasurySpendRecord.Set(cache, sequence, record),
		m.k.EconTreasurySpendYear.Set(cache, types.TreasurySpendYearState{SpendYear: year, SpentAmount: shared.NewAmount(spent)}),
		m.k.EconTreasurySpendSequence.Set(cache, next),
	); err != nil {
		return nil, err
	}
	if err := m.k.sendModuleToAccount(cache, types.TreasuryModuleName, recipient, amount); err != nil {
		return nil, err
	}
	mustEmitHubEvent(cache, &types.EventTreasurySpent{
		SpendSequence: sequence, SourceAddress: treasuryAddress.String(), RecipientAddress: recipientAddress,
		Amount: shared.NewAmount(amount), PurposeCode: req.PurposeCode, Memo: req.Memo, TreasuryVersion: treasury.TreasuryVersion,
	})
	commit()
	return &types.MsgTreasurySpendResponse{
		SpendSequence: sequence, TreasuryBalance: treasury.Balance,
		TreasuryVersion: treasury.TreasuryVersion, SpentInYear: shared.NewAmount(spent),
	}, nil
}

// nextTreasurySpendSequence starts at 1.
func (k Keeper) nextTreasurySpendSequence(ctx context.Context) (uint64, error) {
	sequence, err := k.EconTreasurySpendSequence.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return 1, nil
	}
	return sequence, err
}

// treasurySpentThisYear returns the current spend year and what it has paid.
func (k Keeper) treasurySpentThisYear(ctx context.Context) (year, spent uint64, err error) {
	if k.economics.genesisDay == nil {
		return 0, 0, fmt.Errorf("the genesis day is not wired to this hub keeper")
	}
	genesisDay, err := k.economics.genesisDay.GenesisDay(ctx)
	if err != nil {
		return 0, 0, err
	}
	today := blockSeconds(ctx) / types.SecondsPerDay
	if today < genesisDay {
		return 0, 0, fmt.Errorf("the block time is before the genesis day")
	}
	year = (today - genesisDay) / types.TreasurySpendYearDays
	state, err := k.EconTreasurySpendYear.Get(ctx)
	if errors.Is(err, collections.ErrNotFound) {
		return year, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	if state.SpendYear > year {
		return 0, 0, types.ErrInvariantBroken.Wrap("the stored spend year is in the future")
	}
	if state.SpendYear < year {
		return year, 0, nil
	}
	spent, err = shared.ParseAmount(state.SpentAmount)
	return year, spent, err
}

// checkTreasuryEpochLimits applies the treasury_spend_limit_* parameters: per
// proposal to the message alone, per epoch and per recipient to the epoch's
// payments, those of the older governance content included.
func (k Keeper) checkTreasuryEpochLimits(ctx context.Context, params types.HubParamsV2, recipient string, amount, height uint64) error {
	epochLength := normalizedEpochLengthBlocks(params)
	epoch := epochForHeight(height, epochLength)
	total, toRecipient := amount, amount
	add := func(record shared.Amount, sameRecipient bool) error {
		value, err := shared.ParseAmount(record)
		if err != nil {
			return err
		}
		if total, err = checkedAdd(total, value); err != nil {
			return err
		}
		if sameRecipient {
			toRecipient, err = checkedAdd(toRecipient, value)
		}
		return err
	}
	if state, err := k.TreasurySpendEpoch.Get(ctx, epoch); err == nil {
		if err := add(state.SpentAmount, false); err != nil {
			return err
		}
		raw, _, err := k.requireCanonicalAddress("recipient_address", recipient)
		if err != nil {
			return err
		}
		if paid, err := k.getTreasuryRecipient(ctx, types.NewTreasurySpendRecipientEpochKey(epoch, raw)); err == nil {
			value, err := shared.ParseAmount(paid.SpentAmount)
			if err != nil {
				return err
			}
			if toRecipient, err = checkedAdd(toRecipient, value); err != nil {
				return err
			}
		} else if !errors.Is(err, collections.ErrNotFound) {
			return err
		}
	} else if !errors.Is(err, collections.ErrNotFound) {
		return err
	}
	iter, err := k.EconTreasurySpendRecord.Iterate(ctx, new(collections.Range[uint64]).Descending())
	if err != nil {
		return err
	}
	defer iter.Close()
	for visited := 0; iter.Valid(); iter.Next() {
		record, err := iter.Value()
		if err != nil {
			return err
		}
		if epochForHeight(record.ExecutedHeight, epochLength) != epoch {
			break
		}
		if visited++; visited > maxTreasurySpendsPerEpoch {
			return types.ErrTreasurySpendLimit.Wrapf("an epoch takes at most %d payments", maxTreasurySpendsPerEpoch)
		}
		if err := add(record.Amount, record.RecipientAddress == recipient); err != nil {
			return err
		}
	}
	for _, limit := range []struct {
		name  string
		value uint64
		cap   shared.Amount
	}{
		{"proposal", amount, params.Treasury.TreasurySpendLimitPerProposal},
		{"epoch", total, params.Treasury.TreasurySpendLimitPerEpoch},
		{"recipient", toRecipient, params.Treasury.TreasurySpendLimitPerRecipient},
	} {
		most, err := shared.ParseAmount(limit.cap)
		if err != nil {
			return err
		}
		if limit.value > most {
			return types.ErrTreasurySpendLimit.Wrapf("the %s total %d exceeds the limit of %d", limit.name, limit.value, most)
		}
	}
	return nil
}

func (m *msgServer) ReplaceBuilderSet(ctx context.Context, req *types.MsgReplaceBuilderSet) (*types.MsgReplaceBuilderSetResponse, error) {
	if _, err := m.k.requireEconomics(ctx); err != nil {
		return nil, err
	}
	if err := m.k.assertAuthority(req.GetAuthority()); err != nil {
		return nil, err
	}
	if len(req.ExpectedCurrentSetHash) != shared.Hash32KeySize || req.NextBuilderSetId == "" {
		return nil, types.ErrInvalidBuilder.Wrap("expected_current_set_hash and next_builder_set_id are required")
	}
	cacheCtx, commit := sdk.UnwrapSDKContext(ctx).CacheContext()
	height := sdkContextHeight(cacheCtx)
	effective, err := checkedAdd(height, req.EffectiveDelayBlocks)
	if err != nil || height == 0 {
		return nil, types.ErrInvalidBuilder.Wrap("the effective height is out of range")
	}
	// proposal_id stays zero: the message knows nothing about a proposal.
	params, err := m.k.Params.Get(cacheCtx)
	if err != nil {
		return nil, err
	}
	result, err := m.k.scheduleBuilderSetReplacement(sdk.WrapSDKContext(cacheCtx), params, height, types.ReplaceBuilderSetV1{
		ExpectedCurrentVersion: req.ExpectedCurrentVersion, ExpectedCurrentSetHash: req.ExpectedCurrentSetHash,
		NextBuilderSetId: req.NextBuilderSetId, Members: req.Members, EffectiveHeight: effective,
	}, nil)
	if err != nil {
		return nil, types.ErrInvalidBuilder.Wrap(err.Error())
	}
	if result.Status != shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED {
		return nil, types.ErrInvalidBuilder.Wrap("the list already has exactly these members")
	}
	commit()
	return &types.MsgReplaceBuilderSetResponse{
		NextBuilderSetVersion: result.Pending.NextBuilderSetVersion, NextBuilderSetHash: result.Pending.NextBuilderSetHash,
		EffectiveHeight: result.Pending.EffectiveHeight,
	}, nil
}
