# The program for a chain without the native token

`noded` built from this branch runs only a chain whose business denom is `uusdc`.

- `x/emission` and `x/stakebook` are not part of it: no store, no messages, no queries,
  no block steps. Their source stays in the repository. `make check-split` fails when
  the program is built with them again.
- It refuses a genesis, and the upgrade below refuses a chain, with
  `native_token_enabled`, any `uto1`, or fee rule 5. An ordinary start does not look.
- `x/custody` and `x/timelock` work without them. A custody account holds `uusdc`. Of
  its messages the router refuses the six that belong to a module left out, or to the
  retired way past the wait: AllocateBootstrap, RecallBootstrap, ClaimVested,
  Beneficiary, BuilderPayee and ExpediteUpgrade.
- `x/issuance` mints and burns `uusdc`. The members of custody account 1 mint; the limits
  are `issuance.params` in the genesis, or `economics.issuance_params` in a seed.
  **The amounts for a mainnet are not decided.** The program proposes none, and the check
  of a mainnet genesis refuses `mint_limit` or `daily_mint_limit` at 0. A mint above
  either is refused; only a remint above the limit of the day waits. A burn names its
  withdrawal by a random UUID in lower case.
- The treasury of a new mainnet is empty. The members fund it with a mint whose recipient
  is the account `hub_treasury`; `noded query auth module-account hub_treasury` prints
  its address. Such a mint counts for both limits.
- Validators have one vote each. On a mainnet a proposal also needs a yes from more
  than half of all validators.

## The upgrade `usdc-modules`

It adds the stores `custody`, `issuance` and `timelock` and puts Hub parameter schema version 4 in
force. From then on:

- a GPU node waits 14 days for its bond after it asks for it;
- the treasury pays by `MsgTreasurySpend` and the gateways change by
  `MsgReplaceBuilderSet`, both inside `MsgQueueTimelocked`. The contents
  `ExecuteTreasurySpendV1` and `ReplaceBuilderSetV1` are retired;
- the treasury may spend `economics.treasury_annual_spend_cap` in a year of 365 days,
  counted from 2026-01-01;
- open proposals that would skip the timelock have ended, and their deposits are back.

A record or a proposal that cannot be read or written stays as it is, and the upgrade
goes on. The events `hub_upgrade_record_skipped` and `upgrade_proposal_fault` name each
one; look for them after the upgrade.

On `trueopen-testnet-1`, and on no other chain, the upgrade also opens the custody
accounts 1 to 3, each with five test keys of which three have to agree. Governance gives
them their seats afterwards.

The program mounts the three stores from its first start, so it does not start on an older
chain outside this upgrade. All validators change to it at one height.

`UPGRADING_economic_model.md` and `stakebook_voting_power.md` are about the version with
the native token.
