package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/core/address"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/shared/modulekit"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// ChannelStore holds channel stakes, their daily quota use and the payers
// bound to them. The rows with an index are written only through the methods
// below, which keep the two together.
type ChannelStore struct {
	ChannelStakes    collections.Map[string, types.ChannelStake]
	ChannelDayUsages collections.Map[collections.Pair[string, uint64], types.ChannelDayUsage]
	PayerBindings    collections.Map[string, types.PayerBinding]
	PayerProposals   collections.Map[collections.Pair[string, string], types.PayerProposal]

	// PayerOffers is keyed by payer and channel.
	PayerOffers collections.KeySet[collections.Pair[string, string]]
	// ChannelPayers is keyed by channel and payer, for the channel a binding
	// names and for the previous one.
	ChannelPayers collections.KeySet[collections.Pair[string, string]]
	// ChannelUnbondQueue maps mature time and unbonding id to the channel.
	ChannelUnbondQueue collections.Map[collections.Pair[uint64, uint64], string]
	// ChannelUsageDays is keyed by day and channel.
	ChannelUsageDays collections.KeySet[collections.Pair[uint64, string]]
	// PayerSwitches is keyed by effective day and payer.
	PayerSwitches collections.KeySet[collections.Pair[uint64, string]]
}

func newChannelStore(sb *collections.SchemaBuilder, cdc codec.Codec, addressCodec address.Codec) ChannelStore {
	addressKey := shared.AddressStringKeyCodec{AddressCodec: addressCodec}
	addressPair := collections.PairKeyCodec(addressKey, addressKey)
	dayAddress := collections.PairKeyCodec(collections.Uint64Key, addressKey)
	return ChannelStore{
		ChannelStakes: collections.NewMap(sb, types.ChannelStakesPrefix, "channel_stakes", addressKey, codec.CollValue[types.ChannelStake](cdc)),
		ChannelDayUsages: collections.NewMap(sb, types.ChannelDayUsagesPrefix, "channel_day_usages",
			collections.PairKeyCodec(addressKey, collections.Uint64Key), codec.CollValue[types.ChannelDayUsage](cdc)),
		PayerBindings:  collections.NewMap(sb, types.PayerBindingsPrefix, "payer_bindings", addressKey, codec.CollValue[types.PayerBinding](cdc)),
		PayerProposals: collections.NewMap(sb, types.PayerProposalsPrefix, "payer_proposals", addressPair, codec.CollValue[types.PayerProposal](cdc)),

		PayerOffers:   collections.NewKeySet(sb, types.PayerOffersPrefix, "payer_offers", addressPair),
		ChannelPayers: collections.NewKeySet(sb, types.ChannelPayersPrefix, "channel_payers", addressPair),
		ChannelUnbondQueue: collections.NewMap(sb, types.ChannelUnbondQueuePrefix, "channel_unbond_queue",
			collections.PairKeyCodec(collections.Uint64Key, collections.Uint64Key), collections.StringValue),
		ChannelUsageDays: collections.NewKeySet(sb, types.ChannelUsageDaysPrefix, "channel_usage_days", dayAddress),
		PayerSwitches:    collections.NewKeySet(sb, types.PayerSwitchesPrefix, "payer_switches", dayAddress),
	}
}

func (s ChannelStore) setUsage(ctx context.Context, usage types.ChannelDayUsage) error {
	if err := s.ChannelDayUsages.Set(ctx, collections.Join(usage.ChannelAddress, usage.Day), usage); err != nil {
		return err
	}
	return s.ChannelUsageDays.Set(ctx, collections.Join(usage.Day, usage.ChannelAddress))
}

func (s ChannelStore) removeUsage(ctx context.Context, channel string, day uint64) error {
	if err := s.ChannelDayUsages.Remove(ctx, collections.Join(channel, day)); err != nil {
		return err
	}
	return s.ChannelUsageDays.Remove(ctx, collections.Join(day, channel))
}

func (s ChannelStore) setOffer(ctx context.Context, offer types.PayerProposal) error {
	if err := s.PayerProposals.Set(ctx, collections.Join(offer.ChannelAddress, offer.PayerAddress), offer); err != nil {
		return err
	}
	return s.PayerOffers.Set(ctx, collections.Join(offer.PayerAddress, offer.ChannelAddress))
}

func (s ChannelStore) removeOffer(ctx context.Context, channel, payer string) error {
	if err := s.PayerProposals.Remove(ctx, collections.Join(channel, payer)); err != nil {
		return err
	}
	return s.PayerOffers.Remove(ctx, collections.Join(payer, channel))
}

// setBinding replaces the payer's binding.
func (s ChannelStore) setBinding(ctx context.Context, binding types.PayerBinding) error {
	if err := s.removeBinding(ctx, binding.PayerAddress); err != nil {
		return err
	}
	if err := s.PayerBindings.Set(ctx, binding.PayerAddress, binding); err != nil {
		return err
	}
	return s.indexBinding(ctx, binding)
}

func (s ChannelStore) indexBinding(ctx context.Context, binding types.PayerBinding) error {
	for _, channel := range []string{binding.ChannelAddress, binding.PreviousChannelAddress} {
		if channel == "" {
			continue
		}
		if err := s.ChannelPayers.Set(ctx, collections.Join(channel, binding.PayerAddress)); err != nil {
			return err
		}
	}
	if binding.PreviousChannelAddress == "" {
		return nil
	}
	return s.PayerSwitches.Set(ctx, collections.Join(binding.EffectiveDay, binding.PayerAddress))
}

// removeBinding removes the payer's binding, if there is one.
func (s ChannelStore) removeBinding(ctx context.Context, payer string) error {
	binding, err := s.PayerBindings.Get(ctx, payer)
	if errors.Is(err, collections.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, channel := range []string{binding.ChannelAddress, binding.PreviousChannelAddress} {
		if channel == "" {
			continue
		}
		if err := s.ChannelPayers.Remove(ctx, collections.Join(channel, payer)); err != nil {
			return err
		}
	}
	if err := s.PayerSwitches.Remove(ctx, collections.Join(binding.EffectiveDay, payer)); err != nil {
		return err
	}
	return s.PayerBindings.Remove(ctx, payer)
}

func (s ChannelStore) importChannels(ctx context.Context, gs types.GenesisState) error {
	if err := validateChannelRows(gs); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "channel_stakes", s.ChannelStakes, gs.ChannelStakes,
		func(v types.ChannelStake) string { return v.ChannelAddress }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "channel_day_usages", s.ChannelDayUsages, gs.ChannelDayUsages,
		func(v types.ChannelDayUsage) collections.Pair[string, uint64] {
			return collections.Join(v.ChannelAddress, v.Day)
		}); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "payer_bindings", s.PayerBindings, gs.PayerBindings,
		func(v types.PayerBinding) string { return v.PayerAddress }); err != nil {
		return err
	}
	if err := modulekit.ImportRows(ctx, "payer_proposals", s.PayerProposals, gs.PayerProposals,
		func(v types.PayerProposal) collections.Pair[string, string] {
			return collections.Join(v.ChannelAddress, v.PayerAddress)
		}); err != nil {
		return err
	}
	return s.indexChannels(ctx, gs)
}

// indexChannels rebuilds every index from the imported rows.
func (s ChannelStore) indexChannels(ctx context.Context, gs types.GenesisState) error {
	for _, stake := range gs.ChannelStakes {
		for _, entry := range stake.Unbonding {
			if err := s.ChannelUnbondQueue.Set(ctx, collections.Join(entry.MatureTime, entry.Id), stake.ChannelAddress); err != nil {
				return err
			}
		}
	}
	for _, usage := range gs.ChannelDayUsages {
		if err := s.ChannelUsageDays.Set(ctx, collections.Join(usage.Day, usage.ChannelAddress)); err != nil {
			return err
		}
	}
	for _, binding := range gs.PayerBindings {
		if err := s.indexBinding(ctx, binding); err != nil {
			return err
		}
	}
	for _, offer := range gs.PayerProposals {
		if err := s.PayerOffers.Set(ctx, collections.Join(offer.PayerAddress, offer.ChannelAddress)); err != nil {
			return err
		}
	}
	return nil
}

// validateChannelRows checks the rules one row must keep on its own. The key
// codecs check the addresses.
func validateChannelRows(gs types.GenesisState) error {
	seen := map[uint64]struct{}{}
	for i, stake := range gs.ChannelStakes {
		if _, _, err := stakeSlots(stake); err != nil {
			return fmt.Errorf("channel_stakes[%d]: %w", i, err)
		}
		if len(stake.Unbonding) > maxChannelUnbondings {
			return fmt.Errorf("channel_stakes[%d]: more than %d unbonding entries", i, maxChannelUnbondings)
		}
		previous := uint64(0)
		for j, entry := range stake.Unbonding {
			amount, err := shared.ParseAmount(entry.Amount)
			if err != nil || amount == 0 {
				return fmt.Errorf("channel_stakes[%d].unbonding[%d]: amount must be positive", i, j)
			}
			if entry.Id <= previous || entry.Id >= gs.NextUnbondingId {
				return fmt.Errorf("channel_stakes[%d].unbonding[%d]: ids must ascend and stay below next_unbonding_id", i, j)
			}
			if _, duplicate := seen[entry.Id]; duplicate {
				return fmt.Errorf("channel_stakes[%d].unbonding[%d]: duplicate id %d", i, j, entry.Id)
			}
			if entry.MatureTime < entry.StartTime {
				return fmt.Errorf("channel_stakes[%d].unbonding[%d]: mature_time is before start_time", i, j)
			}
			seen[entry.Id] = struct{}{}
			previous = entry.Id
		}
	}
	for i, row := range gs.ChannelDayUsages {
		if _, err := parseUsage(row); err != nil {
			return fmt.Errorf("channel_day_usages[%d]: %w", i, err)
		}
	}
	for i, binding := range gs.PayerBindings {
		if binding.ChannelAddress == binding.PreviousChannelAddress {
			return fmt.Errorf("payer_bindings[%d]: channel_address and previous_channel_address must differ", i)
		}
	}
	return nil
}

func (s ChannelStore) exportChannels(ctx context.Context, gs *types.GenesisState) (err error) {
	if gs.ChannelStakes, err = modulekit.ExportRows(ctx, "channel_stakes", s.ChannelStakes); err != nil {
		return err
	}
	if gs.ChannelDayUsages, err = modulekit.ExportRows(ctx, "channel_day_usages", s.ChannelDayUsages); err != nil {
		return err
	}
	if gs.PayerBindings, err = modulekit.ExportRows(ctx, "payer_bindings", s.PayerBindings); err != nil {
		return err
	}
	gs.PayerProposals, err = modulekit.ExportRows(ctx, "payer_proposals", s.PayerProposals)
	return err
}

// pruneChannelUsage drops the quota use of days no order can refer to and
// finishes the channel changes that took effect. Both parts are bounded per
// block and nothing else depends on when they run. A row that fails leaves its
// queue, so it does not come first again in every block.
func (k Keeper) pruneChannelUsage(ctx context.Context) error {
	today, err := utcDay(ctx)
	if err != nil {
		return err
	}
	var daysErr error
	if today >= 2 {
		// The current and the previous day are kept.
		daysErr = k.eachChannelRow(ctx, "prune channel usage", k.ChannelUsageDays, today-2, func(ctx context.Context, key dayKey) error {
			return k.removeUsage(ctx, key.K2(), key.K1())
		})
	}
	return errors.Join(daysErr, k.eachChannelRow(ctx, "finish channel change", k.PayerSwitches, today, k.finishSwitch))
}

// finishSwitch forgets the channel a payer has left.
func (k Keeper) finishSwitch(ctx context.Context, key dayKey) error {
	binding, found, err := k.payerBinding(ctx, key.K2())
	if err != nil {
		return err
	}
	if !found || binding.EffectiveDay != key.K1() {
		return k.PayerSwitches.Remove(ctx, key)
	}
	if binding.ChannelAddress == "" {
		return k.removeBinding(ctx, binding.PayerAddress)
	}
	binding.PreviousChannelAddress = ""
	return k.setBinding(ctx, binding)
}

type dayKey = collections.Pair[uint64, string]

// eachChannelRow runs work on its own for each of the first rows of a queue and
// takes a row whose work failed out of the queue.
func (k Keeper) eachChannelRow(ctx context.Context, name string, queue collections.KeySet[dayKey], lastDay uint64, work func(context.Context, dayKey) error) error {
	keys, err := firstKeys(ctx, queue, lastDay)
	if err != nil {
		return err
	}
	for _, key := range keys {
		row := fmt.Sprintf("%d/%s", key.K1(), key.K2())
		run := func(work func(context.Context, dayKey) error, failed func()) {
			step := modulekit.Step{Name: name, Run: func(ctx context.Context) error { return work(ctx, key) }}
			modulekit.RunSteps(ctx, []modulekit.Step{step}, func(ctx context.Context, step string, err error) {
				reportChannelRow(ctx, step, row, err)
				failed()
			})
		}
		run(work, func() { run(queue.Remove, func() {}) })
	}
	return nil
}

// eventChannelRowSkipped reports a stored row that could not be handled. It is
// no typed event: the wire release has none for it.
const eventChannelRowSkipped = "stakebook_channel_row_skipped"

func reportChannelRow(ctx context.Context, step, row string, err error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	sdkCtx.Logger().Error("channel row skipped", "module", types.ModuleName, "step", step, "row", row, "err", err)
	sdkCtx.EventManager().EmitEvent(sdk.NewEvent(eventChannelRowSkipped,
		sdk.NewAttribute("step", step), sdk.NewAttribute("row", row)))
}

// maxChannelPrunePerBlock bounds each part of pruneChannelUsage.
const maxChannelPrunePerBlock = 200

// firstKeys returns the first keys whose day is at most lastDay.
func firstKeys(ctx context.Context, set collections.KeySet[dayKey], lastDay uint64) ([]dayKey, error) {
	keys := []dayKey{}
	err := set.Walk(ctx, collections.NewPrefixUntilPairRange[uint64, string](lastDay), func(key dayKey) (bool, error) {
		keys = append(keys, key)
		return len(keys) == maxChannelPrunePerBlock, nil
	})
	return keys, err
}
