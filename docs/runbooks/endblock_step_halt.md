# Hub EndBlock step failures: warning, halt and recovery

A failing step of the Hub EndBlock does not fail the block. If it keeps failing,
the chain halts on purpose.

## Limit

`max_end_block_step_failure_seconds` (Hub parameters, schema version 4):

- `0`: 100 consecutive failing blocks. This is the default.
- `3600` to `2592000`: the time the step has been failing. Mainnet starts with
  `432000`, five days.

Only time between failing blocks counts, at most 60 seconds per block, so an
unrelated stop of the network does not use up the limit. One good block of the
step sets it back to zero. So does a start from an exported genesis.

## What to alarm on

| Signal | Meaning | Reaction |
| --- | --- | --- |
| Event `hub_endblock_step_error` | A step failed in this block | Look at `error` the same day |
| Event `hub_endblock_step_halt_warning`, log `A HUB ENDBLOCK STEP KEEPS FAILING AND WILL HALT THE CHAIN` | Half of the limit is used up | Page someone. The other half is what is left for a fix |

## Before the halt

1. Read `step` and `error`, find the cause, prepare a fixed binary.
2. Ship it as an ordinary upgrade with a height, before the limit is reached.
3. If the fix needs more time, governance can raise the limit, up to 30 days.

Do not lower the limit while a step is failing, and do not set it to `0`: the 100
blocks may have passed already, and the next failing block then halts the chain.

## After the halt

Every node stops at the same height with `hub endblock step ... has been failing
for ...`. Restarting does not help: the node replays the same block and fails
again. The block was not committed, so nothing has to be rolled back.

1. Stop all validators. Keep `data/` and `config/` as they are. **Never reset or
   delete `priv_validator_state.json`**: a validator that signs the height twice is
   slashed for it.
2. Take a copy of the data directory of one node.
3. Build one fixed binary. It has to make the step succeed on the current state,
   or raise the limit in code from this height on. Try it on the copy first: it
   must commit the stopped height.
4. Give all validators the same binary and its checksum. Nodes that run the old
   and the new one compute different results for this height.
5. Start with the new binary. Blocks go on once validators with more than two
   thirds of the voting power are up.
6. Check that the app hash of the first blocks is the same on every node and that
   `hub_endblock_step_error` no longer appears.
