# ADR 039: Reduce the Maximum Validator Set Size

## Changelog

- 2026-12-18: Initial draft

## Status

Proposed

## Summary

Mainnet allows 100 validators in the active set (`max_validators`), but only 96 are bonded. Because there are free slots, a new validator with 1 TIA of stake enters the active set. This ADR proposes that governance lower `max_validators` from 100 to **80**. Then, to enter the set, a new validator must have more stake than the 80th validator. On 2026-12-18 that was about 5,977 TIA (about $1,460). The change also makes each commit about 54 KB smaller after validators move to ML-DSA-65 consensus keys ([ADR 037](./adr-037-post-quantum-validator-consensus-keys.md)).

`max_validators` is an x/staking parameter that governance can change today. The change needs no code and no network upgrade.

This ADR also gives the data for 75. Its purpose is to support a discussion, so it lists the tradeoffs on each side.

## Context

### Why the entry cost matters

Some bugs can only be exploited by a validator in the active set, for example a bug in vote handling or in Fibre attestations. Other bugs can only be exploited by the block proposer, for example a bug in `ProcessProposal` that another validator would otherwise catch. [docs/ai/invariants.md](../ai/invariants.md) (INV-3) requires the protocol to stay safe with up to 1/3 byzantine voting power. But a bug is by definition a place where the protocol is not safe. For such bugs, the stake an attacker needs to enter the set is the real barrier.

Today that barrier is close to zero:

- x/staking puts the validators with the most stake into the active set, up to `max_validators`. When fewer than `max_validators` validators are bonded, any validator with consensus power of 1 or more enters.
- Consensus power is tokens divided by `sdk.DefaultPowerReduction` (10^6 utia). So 1 TIA of stake gives power 1.
- `min_self_delegation` is chosen by each validator and can be 1 utia. Celestia has no global minimum stake.

### Mainnet snapshot

Data from the public REST endpoint `https://celestia-rest.publicnode.com` at height 16,924,331 (2026-12-18 15:56 UTC, app version 11). The price is the CoinGecko spot price at the same time: $0.244 per TIA. To refresh the data:

```bash
REST=https://celestia-rest.publicnode.com
curl -s "$REST/cosmos/staking/v1beta1/params"
curl -s "$REST/cosmos/staking/v1beta1/pool"
# Bonded validators, largest stake first: rank, stake in TIA, moniker.
curl -s "$REST/cosmos/staking/v1beta1/validators?status=BOND_STATUS_BONDED&pagination.limit=200" \
  | jq -r '.validators | sort_by(-(.tokens | tonumber)) | to_entries[]
      | "\(.key + 1)\t\(.value.tokens | tonumber / 1e6)\t\(.value.description.moniker)"'
# Inactive validators (repeat with BOND_STATUS_UNBONDING).
curl -s "$REST/cosmos/staking/v1beta1/validators?status=BOND_STATUS_UNBONDED&pagination.limit=500" \
  | jq -r '.validators[] | select(.jailed | not) | "\(.tokens | tonumber / 1e6)\t\(.description.moniker)"'
```

The Nakamoto coefficients and the Fibre signature counts below come from the same ranked list: add stakes from the largest (or the smallest) until the sum is more than 1/3 or 2/3 of the total.

| Value | Amount |
| --- | --- |
| `max_validators` | 100 |
| Bonded validators | 96 |
| Total bonded stake | 474,332,439 TIA |
| Validators with 1/3 of the stake (Nakamoto coefficient) | 6 |
| Validators with 2/3 of the stake | 24 |
| Unbonded or unbonding validators | 206, none of them both unjailed and holding 1 TIA or more |
| Stake of the 96th (smallest) validator | 37.1 TIA |

Stake at the ranks that matter for this decision:

| Rank | Stake (TIA) | Share of bonded stake |
| --- | --- | --- |
| 50 | 4,310,775 | 0.909% |
| 60 | 506,294 | 0.107% |
| 70 | 18,446 | 0.0039% |
| 75 | 8,779 | 0.0019% |
| 76 | 8,724 | 0.0018% |
| 80 | 5,977 | 0.0013% |
| 81 | 4,514 | 0.0010% |
| 90 | 1,227 | 0.0003% |
| 91 | 163 | 0.00003% |
| 96 | 37 | 0.00001% |

Stake (TIA) of every validator from rank 71 to rank 96:

| Ranks | Stake |
| --- | --- |
| 71–75 | 17,445 · 16,892 · 16,718 · 8,841 · 8,779 |
| 76–80 | 8,724 · 8,417 · 8,080 · 7,343 · 5,977 |
| 81–85 | 4,514 · 4,512 · 3,536 · 2,879 · 2,867 |
| 86–90 | 2,594 · 2,335 · 2,210 · 1,680 · 1,227 |
| 91–96 | 163 · 139 · 72 · 66 · 58 · 37 |

This ADR does not name the validators, because the ranks change. The forum post before the vote must name them from fresh data (see [Rollout](#rollout)).

The stake is very concentrated. The 21 smallest validators (ranks 76 to 96) hold 67,430 TIA in total, which is 0.014% of the bonded stake. The 16 smallest (ranks 81 to 96) hold 28,888 TIA, which is 0.006%.

The bonded count changes over time. When this ADR was first discussed, mainnet had 92 bonded validators, and the smallest had about 1 TIA. What stays the same is that the set is not full, so the cost to enter is 1 TIA.

### What scales with the number of validators

celestia-core reserves space for the commit in each block based on the actual validator set size (`state.Validators.Size()` in `state/execution.go`), not on `max_validators`. Each signature slot is `MaxCommitSigBytes + 3` = 3,358 bytes with ML-DSA-65 sizing (`MaxCommitBytes` in `types/block.go`). This sizing applies from v13 for every key type.

| Item | Per validator | 96 validators | 80 validators | 75 validators |
| --- | --- | --- | --- | --- |
| Commit reserve per block | 3,358 B | 322 KB | 269 KB | 252 KB |
| Commit data per day at 1 block/s | 290 MB | 27.9 GB | 23.2 GB | 21.8 GB |
| Votes gossiped per height (prevote + precommit) | 2 | 192 | 160 | 150 |
| Fibre signatures for 2/3, largest first | | 24 | 24 | 24 |
| Fibre signatures for 2/3, smallest first (worst case) | | 91 | 75 | 70 |

Notes:

- The commit figures are for a set where every validator uses ML-DSA-65. Until then, Ed25519 commits are about 110 bytes per validator, but the block reserve is already sized for ML-DSA-65.
- An IBC client update carries a commit and two validator sets. ADR 037 estimates 720 KB at 100 ML-DSA-65 validators. This scales about linearly with the set size: about 580 KB at 80 and 540 KB at 75.
- Each Fibre `MsgPayForFibre` carries validator signatures until 2/3 of the voting power has signed, and pays 1,000 gas per signature (`PFFibreGasPerValidatorSignature`). The research note "Fibre Throughput After ML-DSA" found that the number of signatures per message limits Fibre throughput after ML-DSA-65. Removing the smallest validators does not change the best case. It lowers the worst case, when the smallest validators reply first, from 91 to 75 signatures.

## Decision

1. Lower `max_validators` from 100 to **80** with a governance proposal that contains an x/staking `MsgUpdateParams`.
2. Keep `max_validators` a governance parameter. Do not add a param filter or a version-gated constant for it.
3. Do not add a global minimum stake now. See [Alternative Approaches](#alternative-approaches).

### Why 80 and not 75

| | 100 (today) | 80 | 75 |
| --- | --- | --- | --- |
| Stake to enter the set | 1 TIA ($0.24) | about 5,978 TIA ($1,460) | about 8,780 TIA ($2,140) |
| Validators removed now | 0 | 16 | 21 |
| Stake that stops earning rewards | 0 | 28,888 TIA | 67,430 TIA |
| Proposals per day for a validator at the entry stake, at 1 block/s | about 0.0002 | about 1.1 | about 1.6 |
| Commit reserve saved per block, compared to 96 | 0 | 54 KB | 70 KB |
| Validators with 1/3 of the stake | 6 | 6 | 6 |

Both values move the entry cost from about 1 TIA to thousands of TIA. That is the main gain, and 80 gets most of it. Going from 80 to 75 raises the entry cost by about $700 and saves 17 KB more per block, but removes 5 more operators. 80 is also the smaller change, and governance can lower it again later with the same kind of proposal. So this ADR recommends 80 first, and 75 later if the data supports it.

### What the change does and does not protect against

The entry cost is the stake of the validator at rank `max_validators`, plus one unit. It is not a fixed floor:

- It moves with delegations. If delegators leave the smallest validators, the entry cost falls. If fewer than 80 validators have 1 TIA or more, the set has free slots again and the cost to enter goes back to 1 TIA. Today there are no inactive candidates. After the change the 16 removed validators become the candidates.
- The stake is not spent. An attacker keeps it, apart from slashing (2% for a double sign, 0% for downtime on mainnet) and the 14-day unbonding period. A rented or borrowed stake, or a bought validator, also works.
- Proposals are chosen in proportion to voting power. Today a 1 TIA validator is in the set but proposes about once in 474 million blocks, so a proposer attack already needs stake: at 1 block/s, about 5,490 TIA gives one proposal per day. With a cap of 80, the minimum stake to propose at all becomes the entry stake (about 5,978 TIA), which gives about 1.1 proposals per day. So for an attacker who wants one proposal per day, the cap adds little. The large change is for attacks that need only a place in the set: a validator with 1 TIA can no longer vote, gossip votes or sign Fibre attestations.

So the change turns "anyone with 1 TIA" into "anyone with a few thousand dollars of TIA". It does not make exploits expensive. It is a defense in depth step, not a replacement for fixing bugs that a proposer or a validator could exploit.

## Detailed Design

### Is `max_validators` a governance parameter?

Yes. `max_validators` is a field of the x/staking `Params`. The gov module account is the authority for x/staking `MsgUpdateParams`. celestia-app limits that message only with `stakingParamFilter` (`app/param_filters.go`):

- `bond_denom` must stay `utia`.
- `unbonding_time` must stay at `appconsts.UnbondingTime` (1213200s on mainnet). The v11 binary on mainnet checks the same two fields.
- From v13, a new `max_validators` must leave `block.max_bytes` above the size of a header, evidence and a commit from `max_validators` validators (`checkBlockMaxBytesFloor`). Lowering `max_validators` lowers that floor, so this check always passes for this change. At 80 validators the floor is about 1.32 MB with the current 1 MiB evidence limit, far below the 32 MiB `block.max_bytes`.

No upgrade handler writes `max_validators`. The handlers in this repository change only `historical_entries` (and, on Corto, `unbonding_time`) in x/staking, so the proposal can pass before or after v13 and is not undone by it. No code depends on 100: `MaxFibreValidatorSignatures` (1,000) must stay at or above `max_validators`, which still holds.

### What happens on chain when the proposal passes

1. The gov module runs `MsgUpdateParams` in its `EndBlocker` and stores the new parameters.
2. In the same block, the x/staking `EndBlocker`, which runs after the gov one, (`ApplyAndReturnValidatorSetUpdates`) keeps the 80 validators with the most power. The other 16 move from bonded to unbonding. They are not jailed and not slashed. Their delegated tokens move from the bonded pool to the not-bonded pool.
3. celestia-core applies the validator set update two heights later.
4. The removed validators stop earning rewards and stop signing. They can still be slashed for infractions done while they were bonded, until their unbonding completes.
5. Their delegators can redelegate to another validator at once, subject to `max_entries` (7), or undelegate with the normal 14-day unbonding period.
6. A removed validator enters the set again in any later block in which its stake is more than the stake of the 80th validator.

The update removes 0.006% of the voting power, so light clients that use skipping verification are not affected.

### Proposal

`MsgUpdateParams` replaces all x/staking parameters, so the proposal must restate every current value. Query them just before submission:

```bash
celestia-appd query staking params --node <rpc>
```

Example `proposal.json` with the values at height 16,924,331:

```json
{
  "messages": [
    {
      "@type": "/cosmos.staking.v1beta1.MsgUpdateParams",
      "authority": "celestia10d07y265gmmuvt4z0w9aw880jnsr700jtgz4v7",
      "params": {
        "unbonding_time": "1213200s",
        "max_validators": 80,
        "max_entries": 7,
        "historical_entries": 10000,
        "bond_denom": "utia",
        "min_commission_rate": "0.200000000000000000"
      }
    }
  ],
  "metadata": "<link to the forum post>",
  "deposit": "10000000000utia",
  "title": "Reduce max_validators from 100 to 80",
  "summary": "<summary and link to ADR 039>",
  "expedited": false
}
```

```bash
celestia-appd tx gov submit-proposal proposal.json --from <key> --fees <fee> --node <rpc>
```

The mainnet governance parameters at the snapshot height: minimum deposit 10,000 TIA, 7-day voting period, quorum 33.4%, threshold 50%, veto 33.4%.

### Rollout

1. Discuss this ADR and decide the value.
2. Publish a forum post with the data in this ADR and the list of validators that would leave the set. Tell those validators and their delegators directly, at least two weeks before the vote. Some of them are already shutting down (one moniker says "closing Jan 15").
3. Run the same proposal on Mocha and check that the expected validators leave the set, that the chain keeps producing blocks, and that block explorers, indexers and celestia-node handle the change.
4. Submit the mainnet proposal. Refresh the snapshot first, because the ranks change.
5. After it passes, check that the set has 80 validators and that the removed validators are unbonding, not jailed.

## Alternative Approaches

### Keep 100

No validator leaves, and the count of independent operators stays as high as possible. But the set is not full, so the cost to enter stays at 1 TIA. The commit and Fibre costs per validator stay at their current levels. This is the baseline that this ADR argues against.

### Global minimum stake to enter the set

Add a parameter, for example `min_validator_stake`, and leave out of the active set any validator below it. Compared to a lower cap:

- Positive: the entry cost no longer depends on how the stake is distributed. It does not fall when small validators lose delegations, and it does not need a full set.
- Positive: the set size is set by the market, so it can grow if more validators reach the minimum.
- Negative: it needs code. The Cosmos SDK has no such parameter, and `min_self_delegation` is chosen by each validator. It would need a change in the celestia cosmos-sdk fork or in celestia-app, and that change is consensus-breaking and must be version-gated (INV-7). The earliest release is v14.
- Negative: an amount in TIA does not follow the price. Governance must change it when the price moves.
- Negative: it does not limit commit size, because the set can still grow to `max_validators`.

The two approaches can be combined: a cap for the size, and a minimum for the cost. This ADR proposes the cap now, because it needs no code, and leaves the minimum as a possible follow-up.

### Lock `max_validators` so only a network upgrade can change it

The param filter could reject any change to `max_validators`, as it does for `unbonding_time`. This was not chosen. The value is not safety-critical in the way `unbonding_time` is, and governance should be able to tune it as the stake distribution changes. The block size floor check from v13 already stops a value that the block cannot hold.

## Consequences

### Positive

- The cost to enter the active set goes from 1 TIA to about 5,978 TIA (on 2026-12-18), so a validator-only exploit needs real capital.
- About 54 KB less commit data in each block after the move to ML-DSA-65, which is about 4.6 GB per day at 1 block/s. Smaller IBC client updates and light client headers.
- Fewer signatures in the worst case for Fibre certificates (91 to 75).
- Fewer votes to gossip and verify at each height.
- The remaining validators earn a little more, because the removed stake no longer shares rewards. The effect is very small (0.006% of the stake).

### Negative

- 16 operators leave the active set. This lowers the count of independent operators, and it can lower client, location and hosting diversity. Those operators may stop running infrastructure for Celestia.
- The delegators of those validators stop earning rewards until they redelegate.
- It does not change the Nakamoto coefficient, because the removed validators hold almost no stake. The gain is only in entry cost and size.
- The entry cost is not a fixed floor. It can fall if small validators lose stake.
- A smaller cap may make it harder for a new, honest operator to join, because they need thousands of TIA of delegations first.

### Neutral

- No code change and no network upgrade. Governance can change the value again with the same kind of proposal.
- Validators that leave are not slashed or jailed.

## Open Questions

- **Delegation programs.** Do the Celestia Foundation delegation program or other programs delegate to validators near rank 80? If so, a program change could move the entry cost more than the market does.
- **Fibre storage.** The Fibre research note says that Fibre gives every validator a minimum number of rows, so small validators contribute more to Fibre than their stake shows. How much Fibre capacity and redundancy do the 16 removed validators provide?
- **Operator diversity.** Which hosting providers, regions and clients do the removed validators use? A short survey before the vote would show whether the change removes diversity that the set does not have elsewhere.
- **Should 80 be a step toward a smaller set?** The same research note suggests evaluating a 50-validator set for Fibre throughput. That has a much larger effect on decentralization and is out of scope here.

## References

- [ADR 037: Post-Quantum Validator Consensus Keys](./adr-037-post-quantum-validator-consensus-keys.md)
- `app/param_filters.go`: `stakingParamFilter` and `checkBlockMaxBytesFloor`
- `pkg/appconsts/fibre_gas_consts.go`: `PFFibreGasPerValidatorSignature`, `MaxFibreValidatorSignatures`
- celestia-core `types/block.go`: `MaxCommitBytes`, `MaxCommitSigBytes`
- celestia-core `state/execution.go`: commit reserve based on the validator set size
- Cosmos SDK x/staking: `ApplyAndReturnValidatorSetUpdates`
