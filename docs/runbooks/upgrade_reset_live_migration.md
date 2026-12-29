# Upgrade, Reset and Live Migration

Operational procedures for the three ways this chain evolves. It complements the
breaking-change template: the template is the developer's view of a change, this
is the operator's view of landing it.

## Choosing a path

| Situation | Mainnet live | Halt | State kept | Path |
|---|---|---|---|---|
| Pre-mainnet chain-id or genesis change | No | n/a | None | Reset |
| Parameter change by governance | Yes | No | All | Parameter upgrade |
| Store schema change | Yes | Yes | Migrated | Regular upgrade |
| Incident response (funds, consensus fork) | Yes | As short as possible | Migrated | Live migration |

Reset applies only before mainnet. Once mainnet is live, the question is whether
the change fits into a single upgrade plan: if it does, it is a regular halted
upgrade; if it cannot wait for one, it is a live migration.

## Reset (pre-mainnet only)

### Preconditions

- The chain is a testnet or devnet.
- A reset announcement has been published through the breaking-change template,
  covering the new chain-id and any dependency field changes.
- Both the node and keeper maintainers have signed off.

### On each validator

```bash
# 0. Stop
systemctl stop noded

# 1. Back up the old data (optional; a reset may discard it)
tar -czf ~/noded-backup-$(date +%Y%m%d-%H%M).tar.gz ~/.node/data ~/.node/config

# 2. Clear the chain
noded tendermint unsafe-reset-all --keep-addr-book
rm -rf ~/.node/data

# 3. Re-initialise with the coordinated chain-id
noded init "<moniker>" --chain-id "<new-chain-id>"

# 4. Fetch the published genesis
curl -o ~/.node/config/genesis.json <NEW_GENESIS_URL>

# 5. Compare its hash against the announcement, byte for byte
sha256sum ~/.node/config/genesis.json

# 6. Validate it
noded genesis validate

# 7. Start
systemctl start noded

# 8. Confirm blocks are being produced
noded status | jq '.SyncInfo.latest_block_height'
```

### Post-check

| Check | Command | Expected |
|---|---|---|
| chain-id | `noded status \| jq '.NodeInfo.network'` | Matches the announcement |
| Genesis hash | `sha256sum ~/.node/config/genesis.json` | Matches the announcement |
| Parameters | `noded query hub params`, `noded query task params` | Match the new defaults |
| Module accounts | `noded query auth module-account <name>` for each | All present |
| Block production | `noded status \| jq '.SyncInfo.latest_block_height'` | Increasing |

### Rollback

There is no on-chain rollback. If the reset is wrong: stop, restore the backup
tarball, and coordinate either a return to the old chain-id or a further reset.

## Regular upgrade

For a planned breaking change: a new store schema, tightened parameters, a new
module account. Governance passes a plan, the chain halts at the named height,
operators swap the binary, and the migration handler runs at start-up.

### Parameter-only change

If only parameters change — no schema, no wire format, no store key — an
ordinary governance proposal is enough and there is no halt:

```bash
noded tx gov submit-proposal <proposal.json> --from <account> --gas auto
noded tx gov vote <proposal-id> yes --from <account>

# Takes effect on passing; no restart
noded query hub params
noded query task params
```

### Halted upgrade

#### The proposal

Where the chain has `x/timelock`, `MsgSoftwareUpgrade` is accepted only inside
`MsgQueueTimelocked`: the proposal passes, then its message waits for
`delay_seconds`, and only then the plan is stored. The plan height therefore has to
be later than the end of the vote plus the delay, at the measured block time, with
room to spare. A plan whose height has passed when the wait ends is not stored.

Start the new binary on no node before the plan is stored. A node whose binary has the
handler refuses to queue the plan while the others queue it, so its app hash differs from
theirs and it stops. When every validator runs the new binary the plan is not queued at all.

`v0.7.1-version-only` migrates nothing. It rehearses the procedure on a chain that
started with v0.7.

#### Before the halt

| When | Action | Owner |
|---|---|---|
| T-14d | Publish the upgrade proposal | Lead maintainer |
| T-14d | Announce the halt height, the new binary and the migration semantics | Lead maintainer |
| T-7d | Fetch the published binary, compare its SHA-256 with the announcement, and dry-run it locally with `--halt-height` | Each validator |
| T-3d | Take and archive a snapshot | Each validator |
| T-1d | Confirm the proposal reached quorum | Lead maintainer |
| T-0 | The chain halts at the planned height | Automatic |

#### At the halt

```bash
# 1. The log announces the upgrade
journalctl -u noded --since "1 hour ago" | grep UPGRADE

# 2. Stop
systemctl stop noded

# 3. Swap the binary, keeping the old one
mv $(which noded) $(which noded).old
install <new-noded> $(which noded)
noded version

# 4. Snapshot before migrating
tar -czf ~/noded-pre-upgrade-<name>-$(date +%Y%m%d-%H%M).tar.gz ~/.node/data

# 5. Start; the new binary detects the upgrade and runs its migration handler
systemctl start noded

# 6. Watch the migration complete
journalctl -u noded -f | grep -E "migration|upgrade|hub|task"
```

#### After the upgrade

| Check | Command | Expected |
|---|---|---|
| Module versions | `noded query upgrade module_versions` | `hub` and `task` match their new consensus versions |
| Collection counts | Compare pre and post counts per collection | Only the additions and removals the migration documented |
| Escrow | `noded query bank balance <task_escrow_addr> uusdc` | At or below the pre-upgrade value; settlement may release funds |
| Total supply | `noded query bank total-supply` | Unchanged, unless the migration explicitly mints or burns |
| Hook order | Inspect the upgrade plan | Unchanged |
| Block production | `noded status \| jq '.SyncInfo.latest_block_height'` | Increasing |

#### Rollback

Only inside the downgrade window declared in the proposal:

```bash
systemctl stop noded
install $(which noded).old $(which noded)
rm -rf ~/.node/data
tar -xzf ~/noded-pre-upgrade-<name>-*.tar.gz -C ~/
systemctl start noded
```

Past the downgrade window there is no rollback: the rest of the network has
already forked onto the new chain, and the only way out is a forward fix through
the emergency path.

## Adding an upgrade

The upgrade module is wired from genesis: it runs first in the pre-blockers,
its authority is the x/gov module account, and its store key is created with
the chain. A state-breaking change ships in one binary release as follows:

1. Bump `ConsensusVersion` of every module whose state layout or rules change,
   and add the matching entry to `migrations()` in that module's
   `module/migrations.go`. The entry keyed `N` moves state from version `N` to
   `N+1`. A unit test fails if the registered set does not cover exactly the
   range from the genesis version to the current version.
2. Add an `upgrade` entry to `plannedUpgrades()` in `app/upgrades.go`. Its name
   is the plan name governance proposes. Use `storeUpgrades` only when a new
   store key is added, renamed or deleted; a new key prefix inside an existing
   module store needs no entry. Use `afterMigrations` for work that is not a
   per-module migration, such as writing the default of a parameter added by
   the upgrade.
3. Rehearse on a local chain before proposing: the old binary must halt at the
   plan height, the new binary must apply the upgrade, and in-flight tasks must
   settle by their original deadlines.

The upgrade pre-blocker runs before the beacon is written, so migrations always
see the previous layout and the beacon write sees the migrated one.

The upgrade module refuses a handler that is registered before the plan height,
so a binary containing a handler must not be started ahead of the halt.

An upgrade handler that calls `EnsureCrossModuleReferences` applies the strict
check: it passes over no held record and ignores the operator switch, so a
failure stops every node at the upgrade height. Call it only when the drill on a
copy of the live state shows that it passes, held records included.

## Live migration

For a mainnet incident — misdirected funds, a consensus fork, a payload
disclosure, large-scale message abuse — where the fix cannot wait for a normal
upgrade cycle. It differs from a regular upgrade in three ways: the halt window
is at most three hours, in-flight state conversion is permitted, and it may be
combined with temporarily freezing a message type.

### Preconditions

All of:

- The incident is signed off by the lead maintainer and security.
- The fix is merged and tagged.
- An emergency proposal has reached the emergency threshold.
- A postmortem owner is named.

### Procedure

Optionally freeze the implicated message type first:

```bash
noded tx gov submit-proposal <freeze-msg.json> --from <account>
noded tx gov vote <proposal-id> yes --from <account>
```

Then deploy as for a halted upgrade, with a mandatory pre-halt snapshot:

```bash
systemctl stop noded
install <emergency-noded> $(which noded)
tar -czf ~/noded-pre-emergency-$(date +%Y%m%d-%H%M).tar.gz ~/.node/data
systemctl start noded
```

An emergency migration handler must expose a read-only query that lets an
operator confirm the outcome:

| Check | Expected |
|---|---|
| Affected accounts | Match the list the postmortem declared |
| Escrow balance | Matches the final value the proposal declared |
| Rewards and treasury balances | Unchanged from the proposal's statement |
| Frozen message | Broadcasting it returns the disabled-message error |

Publish the postmortem within seven days: the timeline, the state diff by
address and denomination, an audit of the rollback and roll-forward paths, and
the preventive measures.

### Rollback

Effectively none. The downgrade window is zero, because the pre-migration state
is itself the harm. Abandoning an emergency migration requires a second
emergency proposal that moves the state somewhere else; a snapshot rollback is
not an option because it would replay the incident.

### A start refused by a consistency check

At start `noded` checks that the records of the modules agree with each other,
and refuses with `refusing to load inconsistent ...` when they do not. Records
that the chain holds (`noded query held-rows`) are passed over: every node has
the same list, and the node logs `the loaded state has records that are held`.

The held records named there must be the same on every node; compare them when
nodes restart.

`TRUEOPEN_ACCEPT_INCONSISTENT_STATE=1` lets a node start on any other
inconsistency. **Never set it because one node, or only some nodes, refuse to
start.** Decide in this order:

1. Leave the node stopped. Save the full error line, the last committed height
   and the sha256 of the binary. Validators that are still running stay up and
   are not restarted. When every validator is stopped and reports an error, as at
   an upgrade height, there is no healthy node: go on with step 4.
2. Treat it as damaged data on this node first: restore a snapshot of a healthy
   node and keep the current `priv_validator_state.json`. If the node starts
   and the snapshot was not older than the height of the error, the case is
   closed. With an older snapshot, let the node catch up and restart it once
   more: it has to start again.
3. If it reports the same error, restore a snapshot of a second, independent
   node. If that one starts, the first snapshot was damaged. Only when both
   give the same error is the state of the chain itself in question. Escalate.
4. Check every other validator. One that is stopped reports its own error line.
   For one that is running, take a filesystem snapshot of its data directory
   and start the same binary on that copy in isolation: no network, and none of
   the validator's keys.
5. The switch may be set only when **every** validator, or its copy, gives the
   same error with the same binary. Stopped validators are at the same height;
   a copy of a running one is not below the height of the error. Two people
   confirm this from the saved lines. Nodes that are running do not need it until they
   restart. If a single result differs, go back to step 2 for that node.
6. Remove the switch as soon as nodes start without it. Until then each start
   logs `starting because the operator accepted it`; report that line, because
   the cause still needs a fix.

Equal app hashes do not prove that the data of a node is intact: the hashes of
stored records are not computed again when the state is loaded. On a damaged
node the switch does not help either; the node starts but cannot follow the
chain.

The switch does not change how blocks are computed. It has no effect on the
checks of the chain-id, the store version or the configuration of a scheduled
upgrade.

## Common checks

Before any path:

- [ ] The new binary has replayed the same pre-upgrade snapshot on a
      three-validator devnet, deterministically
- [ ] Genesis hash, upgrade name and height are announced
- [ ] Snapshots archived (except for a reset, which may discard history)
- [ ] `docs/static/openapi.json` regenerated if the surface changed
- [ ] Downstream consumers notified

After any path:

- [ ] Blocks are being produced
- [ ] Parameters match the new specification
- [ ] Total supply holds
- [ ] Every module account exists with an explainable balance
- [ ] Hook order unchanged
- [ ] Module versions updated (upgrade path only)
- [ ] No unexpected alerts on the dashboards

## What the implementation currently guarantees

- Hub and task both export parameters, parameter metadata, business primaries,
  cursors and terminal summaries.
- `InitGenesis` rebuilds derived indexes and refcounts and runs the cross-module
  invariants in both directions.
- Export writes the chain id; continuation resumes at export height plus one.
- The store schema is a fresh V1 at genesis; no older debug data is migrated.
- The upgrade module is wired from genesis, with x/gov as its authority; Hub and
  Task register migrations through their `ConsensusVersion`, and the registry
  is empty until the first post-genesis change.
- Module account balances, settlement and finality state, rewards, beacon state
  and cleanup state all have export, init and restart coverage.
- Any future schema bump must ship an explicit migration handler or an explicit
  reset decision. A tolerant decoder is not an acceptable substitute.

## Division of responsibility

The keeper modules own the data transformation inside a migration handler and
the business logic inside an emergency handler.

This repository's operational surface owns upgrade handler registration and
binary release, the start and stop ordering, the pre- and post-checks, the
downgrade semantics, and the replay verification in CI and on localnet.

Both sides touch the module consensus version, the migration function
registration, and parameter defaults and clamps.

## Known limitations

- There is no built-in snapshot restore; operators archive and restore
  `~/.node/data` themselves.
- The downgrade window is not yet a governance parameter; each proposal states
  it explicitly.
- "Zero downtime" for a live migration is an upper-bound goal. In practice a
  block-time gap of a few minutes still occurs.
- Until a schema version is exposed on-chain, confirming that a node upgraded
  relies on `noded version`, not on chain state.

## Related

- `../templates/breaking_change_migration.md`
- `release_artifacts.md` — producing and verifying the new binary
- `mainnet_devnet_config.md` — per-environment configuration
- [Cosmos SDK x/upgrade](https://docs.cosmos.network/main/build/modules/upgrade)
- [CometBFT unsafe-reset-all](https://docs.cometbft.com/main/tools/reset-priv-validator)
