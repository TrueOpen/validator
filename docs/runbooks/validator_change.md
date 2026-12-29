# Adding and removing a validator

One governance proposal adds or removes one validator while the chain runs. No node is
restarted and no block is skipped. This is for a chain without a bridge; with one, the
change must be paired with a bridge cutover.

## Rules the chain enforces

- One validator per proposal, and the change must be in force (two blocks) before the
  next proposal runs.
- A removal leaves at least three active validators, and they must hold more than two
  thirds of the power there was. Jailed validators do not count.
- A new validator gets `validator_bond_unit` of the bond coin, created for it. Its
  operator account must not hold any of that coin before.
- The consensus key of a removed validator can never be used again on the chain.
- The proposal carries its own number. If another proposal is submitted first, the
  transaction fails; write the file again and resend it.
- The change takes effect when the vote ends. It does not wait in the timelock, so
  nobody can cancel it after the vote.

## Adding one

**1. On the new machine**, set the node up as a full node with the genesis and the
peers of the chain, and let it catch up. Its keys must be new, never copied from
another validator.

```bash
noded keys add validator --home <home>          # the operator account
noded beacon vrf-keygen --home <home>           # config/vrf_key.json
noded status --home <home> | jq .sync_info      # catching_up must be false
```

Send the operator account some `uusdc`: it pays the fee of the transaction in step 5.

**2. Still there**, print the public data of the candidate and send the file to whoever
submits the proposal. The command generates `config/bridge_signer_key.hex` when there is
none; back it up with the other keys.

```bash
noded validator-change candidate <operator-address> \
  --chain-id <chain-id> --home <home> > candidate.json
```

**3. Any current validator** checks the file, writes the proposal and submits it. The
disclosure is the document about the candidate that the voters read. Publish it: the
proposal carries only its SHA-256.

```bash
noded validator-change add candidate.json --disclosure about.md \
  --chain-id <chain-id> > add.json
noded tx gov submit-proposal add.json --from <key> --chain-id <chain-id> \
  --gas 600000 --fees 6000uusdc
```

**4. The validators vote.** It needs a yes from more than half of all of them. Before
voting, compare the operator address and the consensus key of the proposal with what the
operator of the new machine reads out over another channel. The chain cannot tell whose
consensus key it is: the signature in `candidate.json` covers only the bridge signer.

```bash
noded comet show-validator --home <home>        # on the new machine
noded query gov proposal <proposal> -o json     # consensus_pubkey must be the same key
```

```bash
noded tx gov vote <proposal> yes --from <key> --chain-id <chain-id> --gas 300000 --fees 3000uusdc
```

**5. As soon as the vote has passed**, the new validator registers its VRF key. The chain
takes the key only from a validator, so this cannot be done before.

```bash
noded beacon vrf-pop <operator-address> 1 --chain-id <chain-id> --home <home>
noded tx hub register-vrf-key --participant-type validator \
  --vrf-pubkey <vrf_pubkey> --vrf-key-pop <vrf_key_pop> --vrf-authorization-nonce 1 \
  --from validator --home <home> --chain-id <chain-id> --gas 400000 --fees 4000uusdc
```

The key works from the next epoch. Until then the others refuse the blocks the new
validator proposes: the chain goes on, but the blocks at its turns need a second round.
On a local chain of five validators that was every fifth block, at most 2.6 seconds after
the one before instead of 0.8, and it ended with the epoch. To keep that short, submit the proposal so that the vote
ends shortly before the end of an epoch (`epoch_length_blocks`).

**6. Check.**

```bash
noded query staking validators                   # one more validator, BOND_STATUS_BONDED
noded query hub vrf-key <operator-address> --participant-type validator
                                                # active_vrf_pubkey is set after the epoch
```

## Removing one

```bash
noded validator-change remove <operator-address> --chain-id <chain-id> > remove.json
noded tx gov submit-proposal remove.json --from <key> --chain-id <chain-id> --gas 600000 --fees 6000uusdc
```

Vote as above. The validator that leaves should keep its node running until the change
is in force, or its missed blocks count against the others. Then stop it, and never start
another node with its consensus key. Its stake is destroyed at the end of the unbonding
time; nobody receives it.

## When it does not work

| What you see | Why |
|---|---|
| `proposal_id does not match assigned proposal` | Another proposal came first. Write the file again |
| `the candidate signed for chain ...` | `candidate.json` was made with another `--chain-id` |
| `bridge signer PoP ...` | The file was changed after it was made |
| The proposal is `FAILED` | `failed_reason` of `noded query gov proposal <n>` says which rule refused it |
| The new validator never proposes | Its VRF key is not registered or the epoch is not over: see step 6 |
