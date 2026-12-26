package types

import "cosmossdk.io/collections"

// Channel indexes. All of them are rebuilt from the exported rows.
var (
	// PayerOffersPrefix lists the offers by payer.
	PayerOffersPrefix = collections.NewPrefix(20)
	// ChannelPayersPrefix lists the payers by channel.
	ChannelPayersPrefix = collections.NewPrefix(21)
	// ChannelUnbondQueuePrefix lists the unbonding entries by mature time.
	ChannelUnbondQueuePrefix = collections.NewPrefix(22)
	// ChannelUsageDaysPrefix lists the quota use by day, for pruning.
	ChannelUsageDaysPrefix = collections.NewPrefix(23)
	// PayerSwitchesPrefix lists the bindings that still name a previous channel
	// by the day they take effect.
	PayerSwitchesPrefix = collections.NewPrefix(24)
)
