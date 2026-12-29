# Upgrading to the economic model release

This page is about a chain with the native token. For the program without it see
[UPGRADING_usdc.md](UPGRADING_usdc.md).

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
- Hub responses: `registration_deposit_paid` stays unset, as it does from version 4 on.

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

## A day of the emission that does not settle

Alert on these events of `x/emission`:

| Event | Meaning |
| --- | --- |
| `EventDaySettlementFailed` | A day could not be settled. The next block tries again. |
| `EventLedgerStepFailed` | Another step of a day failed; `step` names it. |
| `model_gate_failed` | The limits of a model could not be computed for a day. It is emitted in every block until the day is finished, so group the alerts by day. |
| `day_set_aside` | The day failed ten times. The days after it go on, and the most it can pay is reserved. |

The count of ten includes failures of other steps of the same day, so a day can be set
aside at its first failed settlement. That does no harm. A day that was set aside is
tried again every 1,000 blocks. When it succeeds, it is paid like any other day, later.

While a day is set aside no later day expires, each claim starts at the oldest day that
has not expired, and its reserve stays out of the bucket. Nobody loses anything, but
state and the gas of a claim grow. Do not leave it for more than a few days:

1. Read `last_failure_reason` of the day record, and find the row that cannot be read or
   does not add up. The log of any node has the text of a panic, which the event has not.
2. Prepare an upgrade whose handler repairs the row. The next attempt settles the day.
3. Only if the row cannot be repaired, let the handler call `EmissionKeeper.VoidDay`. The
   day then pays no reward to anybody, its reserve goes back into the bucket, and the
   days after it can expire. Announce it before the vote: this cannot be undone.

Two failures still hold back the days after them, both only when a stored row is damaged:

- `step` is `set the day aside`: the parameters or the bucket the day needs cannot be
  read, so its reserve is unknown. No later day settles.
- `step` is `mature rewards` and no day after it matures: the day could not be minted.

`VoidDay` does not help with these. Orders are paid as usual meanwhile, and the days wait
with their rows. Repair the row in an upgrade; the chain catches up by itself.

## Before turning fee rule 5 on

Fee rule 5 lets orders earn emission. It needs dispatch challenge windows of at least
3,600 and 900 blocks; 7,200 and 1,800 are recommended, and a mainnet genesis must have
them from the start. The upgrade above leaves it off, a vote
cannot change `fee.fee_rule_version`, and a mainnet genesis with it is refused
while `feeRule5Ready` in `app/mainnet_genesis_econ.go` is false. Only an upgrade
handler that calls `MigrateFeeRuleV5` can start it on a running chain. Set
`feeRule5Ready` to true only when the limits on concentrated orders are in force
and every other point of the release checklist is done.

From fee rule 5 on a reference Verifier needs a bond of its own of at least the floor of
the resource tier of the model's profile, or the lower one it joined under. Bootstrap
funds do not count. Before turning it on, check `active_bond` of every active reference
Verifier for every model and environment class it covers. When none of them reaches the
floor, new orders of that model and environment class are paused.

**Such a pause does not end when the bond is topped up.** After the top-up, a governance
message has to lift it: set the list again with `MsgSetReferenceVerifiers`, or send
`MsgResumeModelEnvDispatch` for the model and the environment class. The event
`EventModelEnvDispatchResumed` confirms it. Alert on paused model and environment classes.

Two limits decide how much of what a GPU node does earns emission on a UTC day. Neither
one refuses an order, stops a node or changes what it is paid for its orders:

- `reward_flow_bps_of_bond` of the emission parameters: how much flow counts, as a part
  of the node's bond. Zero means 2,500 basis points.
- `operator_daily_reward_bps_of_bond`: the largest INFERENCE and CHECKER reward of one
  operator over all models, as a part of its bond. What is above it stays in the bucket.
  The bond of an operator that takes no orders is read when its check fees are recorded:
  its own bond, what it is unbonding until that can be withdrawn, and its bootstrap funds.
  A bootstrap slot that is being taken back does not count, as for the nodes in the pool.
  Zero sets no limit. A mainnet genesis must set it and starts with 500, which is 5%.

Both belong to the day an order was recorded for dispatch, not to the day it became
final: the orders of one record day share its limits, whatever days they became final on,
and what a record day leaves is not added to another. The emission itself is that of the
day the order became final on. An order whose record day is not known, or more than 14
days ago, counts for the day it became final on. The chain keeps the rows this needs for
14 days after the day they belong to, and the bonds for 17 days.

These rows start with the economic model. They are not made up for days recorded before
it, so a chain must not run an earlier version of this ledger with orders in it and then
upgrade to this one. No chain does.

A day that was set aside and is settled later has the same limits as any other. What the
days settled before it used of a record day is no longer left for it.

The part of a node's flow that is above its daily limit takes the same part of the check
fees of its orders out of the emission. The Verifiers are paid those fees in full.

Both take effect from the next day after a change.

`service.worker_quota_period_value_bps_of_bond` is another limit: above it a node is not
eligible for an order. It must be 0 in a mainnet genesis. On a running chain set it to 0
by a vote when nodes are not to be refused orders.

If the candidate pool cannot be read, a day with orders waits up to an hour for its
close. After that only the exempt amount of each node counts, and the event
`weight_shares_missing` is emitted. Alert on it.
