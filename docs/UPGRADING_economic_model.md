# Upgrading to the economic model release

## One height, all validators

This binary replaces the previous one **only in an upgrade with a height**: every
validator stops at that height and starts again with the new binary. Never replace
it node by node, not even while the economic model stays off. Two binaries side by
side can compute different block results for the same block. The network then
splits or stops.

Do not replay blocks from before the upgrade height with this binary either.

## Upgrading straight from v0.6.19

The binary of v0.6.19 does not contain v0.6.18: its Hub module has version 8 and it
has no `x/evidence` store. On such a chain this upgrade therefore also brings
everything v0.6.18 stands for, **whether or not the native token is on**, so on the
public testnet too:

- the Hub module goes from version 8 to 9;
- the `x/evidence` store is added. A validator that CometBFT reports for signing two
  blocks at one height loses `slashing.slash_fraction_double_sign` of its stake and
  is **removed from the validator set for good**. Before, such evidence had no effect.
  Every operator must know this before the vote: one consensus key must never run on
  two machines, not even during a move or a restore;
- a standalone `BurnBondV1` can retire a validator whatever its stake, and
  `MintBondV1` refuses a consensus key that was retired or removed.

This binary mounts `x/evidence` and the four economic stores from its first start.
Put on an older chain outside this upgrade, it does not start (`version of store ...
mismatch`). So the chain must finish v0.6.19 with the binary built for it, and until
this upgrade has run, a fix for the running chain is built from a commit before the
economic model, not from the branch that contains it.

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

## Emission rate by utilization

`emission_rate_tiers` lowers the emission rate of a model that is well used. It is empty
by default, which keeps `emission_rate_ppm` for every model, so nothing changes until a
genesis file or a vote sets it. A mainnet genesis should set it; the recommended values
are the `RecommendedEmissionRate*` in `x/emission/types/emission_rate.go`:

| Utilization from | Rate |
|---|---|
| 0 | 0.33 (`emission_rate_ppm`) |
| 2% | 0.26 |
| 4% | 0.20 |
| 7% | 0.165 |
| 10% | 0.14 |
| 15% | 0.12 |
| 20% | 0.11 |
| 25% | 0.10 |

They go with a `concentration_multiple_bps` of 30000. Review them together.

The utilization of a model on a day is its flow after the limits, divided by its pool
stake times `service.worker_quota_period_value_bps_of_bond`. The larger of the day and
the average over `emission_rate_average_days` applies. A model with fewer than
`emission_rate_min_entities` independent entities earns the last tier. A rate falls at
once, and rises only when the utilization is below the tier by
`emission_rate_raise_margin_bps`.

The rate of a day is fixed when the day closes and recorded in
`DayModelFlow.emission_rate_ppm`. Rewards that wait for their mint do not change with
later rates. Emission that is not paid stays in the bucket.

The concentration limit compares a node with its part of the stake in the pool of the
model. The bond of a node is divided evenly over the models it can be drawn for, as it
is for the pool stake itself: every whitelisted model that any read of the pool in the
last three days found it available for. A model it no longer serves counts until those
days have passed. The same part of the bond bounds what the flow of the node on a day
may count for on each model. Only list models a node really serves. A node whose bond is
at least the minimum stake times the models it serves keeps its ordinary flow under the
concentration limit.
