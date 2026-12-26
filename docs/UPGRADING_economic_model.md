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

## Before turning fee rule 5 on

Fee rule 5 lets orders earn emission. The upgrade above leaves it off, a vote
cannot change `fee.fee_rule_version`, and a mainnet genesis with it is refused
while `feeRule5Ready` in `app/mainnet_genesis_econ.go` is false. Only an upgrade
handler that calls `MigrateFeeRuleV5` can start it on a running chain. Set
`feeRule5Ready` to true only when the limits on concentrated orders are in force
and every other point of the release checklist is done.

Until then a gateway's matured stake stays locked on a chain with the native token,
because x/task lists a gateway's open orders only under fee rule 5.
