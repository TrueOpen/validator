# Voting power snapshots

This page is about a chain with the native token. For the program without it see
[UPGRADING_usdc.md](UPGRADING_usdc.md).

`x/stakebook` keeps the voting power of real stake by height. This page lists
what a caller and an operator must know; the rules of each row are in the
comments of `stakebook/v1/stakebook.proto`.

## Life of a proposal

| Moment | Function | Fixed from then on |
|---|---|---|
| Created | `SnapshotProposal` | Height the power is read at (the block before), total power, tier, whether stake decides |
| Voting period starts | `StartProposalVoting` | Pass rule of the tier |
| A delegator votes | `OverrideValidators` | The delegated power its validators no longer vote with |
| Ended, for any reason | `CloseProposal` | The snapshot is released; the tally stays |

x/gov has no hook for the start of the voting period. `AfterProposalDeposit`
runs after the deposit that starts it, so its handler calls
`StartProposalVoting` when the proposal's status is the voting period. Later
calls change nothing. Until then `tier_params` is empty, also in an exported
genesis state, the query shows the rule the parameters hold now, and
`ProposalPassRule`, `ProposalVoterPower` and `OverrideValidators` fail.

x/gov calls no hook when a proposal is cancelled. The prune step therefore asks
x/gov about the oldest open snapshot in every block and releases it when the
proposal is gone.

## Limits

- Stake added in the block before a proposal counts. What keeps it from being
  borrowed for one vote is the unbonding time, so the deposit period plus the
  voting period must not be longer than the shortest unbonding time.
- **An export for zero height cannot be imported once there are voting rows.**
  The rows keep the heights of the old chain, and a chain that starts at height
  1 refuses rows from its own future: they would hide every later change. Use a
  normal export, which continues at the next height.
- The genesis state does not hold which delegators have voted. After an import,
  call `RestoreProposalVoter` for every vote x/gov holds; otherwise a delegator
  who votes again takes its power from its validators twice.
