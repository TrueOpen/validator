# Upgrading to the economic model release

## One height, all validators

This binary replaces the previous one **only in an upgrade with a height**: every
validator stops at that height and starts again with the new binary. Never replace
it node by node, not even while the economic model stays off. Two binaries side by
side can compute different block results for the same block. The network then
splits or stops.

Do not replay blocks from before the upgrade height with this binary either.

## What stays the same while Hub schema_version is below 4

- State: no new table is written. Existing rows keep their bytes.
- Hub gas: the new checks read the parameters without charging gas, so `gas_used`
  of a transaction is what it was.
- Hub responses: `registration_deposit_paid` stays unset.

The Hub unit tests of the previous code were run against both versions and their
gas compared; that is evidence, not proof for every transaction.

## What differs all the same

- Transactions that carry one of the new messages (`MsgDelistModel`,
  `MsgRefundModelRegistrationDeposit`, `MsgTreasurySpend`, `MsgReplaceBuilderSet`,
  `MsgRegisterBondFunder`). The old binary cannot decode them; this one decodes
  them and refuses them. Code and gas of the result differ, and anyone can send one.
- EndBlock has two more Hub steps and one more invariant. They use no transaction
  gas and write nothing below schema version 4.
- Changes of other modules in the same release are not covered by this list. The
  Task module reads more in some V1 transactions, so their gas differs.

## Before turning the economic model on

- `dispatch_weight.stakeless_admission` must be false. It and the economic model
  exclude each other, and it cannot be turned off again. `MigrateHubEconomics`
  refuses a chain that has it on before it writes anything, and the whole upgrade
  fails with it, so query it before setting a height. A chain with the native
  token cannot get there: its genesis and its parameter updates refuse the switch
  at every schema version.
- `phase0.native_token_enabled` is fixed at genesis. On a chain without it the
  upgrade leaves the economics group off.
- `MigrateHubEconomics` runs after the native token and the stakebook are on. It
  reports every existing bond to voting power; nothing is reported before it.
- Orders in flight at the upgrade hold back the support cleanup of every delisted
  model until the last of them is final, since Hub does not know their models.
  Nothing else waits for them.

## Open proposals at the upgrade height

From the upgrade on, a proposal may carry an economic message only inside
`MsgQueueTimelocked`. That is checked when a proposal is submitted, so a proposal
from before the upgrade was never held to it: without further care it would pass
later and take effect at once, without the 48 hours.

The upgrade handler therefore ends every open proposal, in its deposit or voting
period, that the check refuses now. Such a proposal gets the status failed with the
reason, its deposits are returned in full, its votes are removed, and an
`active_proposal` or `inactive_proposal` event with `proposal_result=proposal_failed`
is emitted. Every other proposal goes on. On a chain with the native token this also
covers the contents `ExecuteTreasurySpendV1` and `ReplaceBuilderSetV1`, which the
economics group retires.

Announce it before the upgrade: a parameter change that is still open at that height
has to be submitted again, wrapped. Better let such votes end first.

## Block work and faults of one node

Block steps that fail on their own are dropped and reported, and the chain goes on.
A failed read of the store is not such a failure: the node stops with the error, as
it does elsewhere, because going on would give it a state of its own. Restart it, and
restore the data directory if it stops again at the same place.

## Before turning fee rule 5 on

Fee rule 5 lets orders earn emission. It needs dispatch challenge windows of at least
3,600 and 900 blocks; 7,200 and 1,800 are recommended, and a mainnet genesis must have
them from the start. The upgrade above leaves it off, a vote
cannot change `fee.fee_rule_version`, and a mainnet genesis with it is refused
while `feeRule5Ready` in `app/mainnet_genesis_econ.go` is false. Only an upgrade
handler that calls `MigrateFeeRuleV5` can start it on a running chain. Set
`feeRule5Ready` to true only when the limits on concentrated orders are in force
and every other point of the release checklist is done.

The settlement period of the order quota is a number of blocks, and
`service.worker_quota_period_value_bps_of_bond` is meant for one day. What an order of
a node earns emission for is bounded per UTC day, whatever the block time is. So a
period that takes less than a day costs a fully used node emission: it can take more
orders than count.

Rather make the period too long than too short. Set
`verification.batch_settlement_period_blocks` to 86,400 divided by the block time the
network really has, plus 2% to 5%. 172,800 is one day at 0.5 seconds, so 180,000 is a
good value there. Raise it soon after the blocks become faster.

A change of `service.worker_quota_period_value_bps_of_bond` moves the bound per UTC day
from the next day on. Zero turns the order quota off but not that bound, which is then
1,428 basis points of the bond.

If the candidate pool cannot be read, a day with orders waits up to an hour for its
close. After that only the exempt amount of each node counts, and the event
`weight_shares_missing` is emitted. Alert on it.
