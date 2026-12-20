# ADR 039: Reduce the Maximum Validator Set Size

## Changelog

- 2026-12-18: Initial draft
- 2026-12-18: Put the tradeoffs first, compare set sizes from 50 to 90, and leave the size open for discussion

## Status

Proposed. The new set size is not decided.

## Summary

Mainnet allows 100 validators in the active set (`max_validators`), but only 96 are bonded. Because there are free slots, a new validator with 1 TIA of stake enters the active set. So any bug that only a validator in the set can exploit costs an attacker almost nothing to reach.

`max_validators` is an x/staking parameter that governance can change today, with no code change and no network upgrade. This ADR first lists the tradeoffs of a smaller set, so that we can agree on them. Then it compares candidate sizes of 50, 60, 70, 80 and 90. The size is chosen in the discussion.

## Context

Some bugs can only be exploited by a validator in the active set, for example a bug in vote handling or in Fibre attestations. Others can only be exploited by the block proposer, for example a bug in `ProcessProposal`. The protocol must stay safe with up to 1/3 byzantine voting power, but a bug is a place where it is not safe. For such bugs, the stake an attacker needs to enter the set is the real barrier.

Today that barrier is close to zero. x/staking puts the validators with the most stake into the active set, up to `max_validators`. When the set is not full, any validator with 1 TIA (consensus power 1) enters. Celestia has no global minimum stake.

Mainnet on 2026-12-18 (height 16,924,331, $0.244 per TIA):

- 96 bonded validators, 474 million TIA bonded. No inactive validator is both unjailed and holding 1 TIA or more.
- The stake is very concentrated: 6 validators hold 1/3 of it, and 24 hold 2/3. The 21 smallest validators hold 0.014% of it.
- The stake drops sharply between rank 60 (506,294 TIA) and rank 69 (35,539 TIA).

## Tradeoffs of a smaller set

This section lists the effects without a specific size. [Candidate set sizes](#candidate-set-sizes) shows how large each effect is for each size.

### Benefits

1. **Higher cost to enter the set.** The cost to enter becomes the stake of the validator at rank `max_validators`. This protects against bugs that need only a place in the set: vote handling, vote gossip, Fibre attestations.
2. **Higher minimum stake to propose.** Proposers are chosen in proportion to voting power. Today a 1 TIA validator is in the set but almost never proposes. With a smaller set, the smallest possible proposer holds the entry stake. For an attacker who wants one proposal per day (about 5,490 TIA at 1 block/s), the cap only matters when the entry stake is higher than that.
3. **Smaller blocks and less bandwidth.** With ML-DSA-65 consensus keys ([ADR 037](./adr-037-post-quantum-validator-consensus-keys.md)), each validator adds 3,358 bytes of commit to every block, and about 7 KB to every IBC client update. celestia-core reserves commit space for the actual set size, so each removed validator gives that space back to transactions.
4. **Less consensus work.** Fewer votes to gossip and verify at each height.
5. **Higher Fibre throughput after ML-DSA-65.** See [Effect on Fibre](#effect-on-fibre).
6. **Less Fibre upload per blob.** See [Effect on Fibre](#effect-on-fibre).
7. **Better validator economics.** If delegators redelegate, the stake of removed validators moves to the validators that stay. Most of the smallest validators earn very little at a 20% commission, and some are already shutting down.

### Costs

1. **Fewer independent operators.** Fewer hosting providers, regions, jurisdictions and client setups. Voting power decides safety, but operator count still matters for things not weighted by stake: who runs infrastructure for Celestia, how many parties must cooperate to censor at the social layer, and how many operators can respond in an incident.
2. **Less Fibre redundancy.** Small validators each store a fixed minimum share of every Fibre blob, so removing them lowers the number of extra copies. The protocol's guarantee does not depend on those copies. See [Effect on Fibre](#effect-on-fibre).
3. **Displaced stake can concentrate.** Delegators of removed validators stop earning rewards until they redelegate. If they move to the largest validators, the Nakamoto coefficient can fall.
4. **Harder for new honest operators to join.** A new operator must first attract the entry stake in delegations. Incumbents are more protected from competition.
5. **Governance and community cost.** Removed validators and their delegators are likely to oppose the proposal. A large cut can read as a step away from decentralization.

### Effect on Fibre

Fibre splits each blob into 4,096 original rows and erasure-codes them into 16,384 rows (`fibre/protocol_params.go`). The client sends every validator in the set its share of rows (`fibre/validator/set.go`, `Assign`):

- A validator gets rows in proportion to its stake: `ceil(4096 × 3 × stake share)`. So any group of validators with 1/3 of the stake holds 4,096 rows, which is enough to rebuild the blob. This is the availability guarantee, and it holds for any set size.
- Every validator gets at least 148 rows (`MinRowsPerValidator`, set by 100-bit unique decoding security), whatever its stake. 148 rows are 3.6% of the blob, the share of a validator with 1.2% of the stake. Today 73 of the 96 validators are at this floor.

So small validators do much more Fibre work than their stake shows, but the guarantee does not count on that work. Removing them has these effects:

- **Upload and storage per blob fall.** In row data, the client uploads, and the network stores, 4.6 times the blob size today. 3 times is the stake-proportional part; the rest comes from the 148-row floor. At 60 this falls to 3.3 times, 28% less. Each validator also gets fixed data with every blob: a 64 KiB `Rlcs` vector, a 452-byte proof and index for each row, and a payment promise. Counting all bytes, the upload for a 128 MiB blob falls from 4.7 to 3.4 times its size at 60, and for a 1 MiB blob from 18.8 to 13.0 times (31% less). The fixed data makes the saving larger for small blobs.
- **Redundancy falls by the same amount.** Fewer extra copies, and fewer validators to download rows from. The rows needed to rebuild a blob are still held by any 1/3 of the stake.
- **The load on the largest validators does not change.** The largest validator stores 1,464 rows per blob today, 1,470 at 60 and 1,543 at 50, because the removed stake is small. The largest validators receive the most data, so a smaller set does not raise the load that limits them.
- **More Fibre messages fit in a block.** Each `MsgPayForFibre` (PFF) carries one ML-DSA-65 signature (about 3.3 KB) per signer. With many signatures, the 32 MiB block fills before the limit of 500 messages. The [candidate set sizes](#candidate-set-sizes) table estimates how many messages fit at the median signature count.

#### Measured Fibre throughput

In the December 13, 2026 experiment ("Fibre Throughput After ML-DSA"), four AWS validators produced blocks with a one-second target and a 500-PFF cap. Each ran on a c8a.8xlarge instance with a 16-vCPU process quota. The test simulated larger Fibre signer sets with real ML-DSA-65 signatures and verification. It excluded shard uploads, storage and competing traffic.

The experiment used mainnet voting power at height 16,773,230, earlier than the snapshot below. The top 50 held 94.9% of the total. For each PFF, the client shuffled the signers and collected signatures until it reached two-thirds of the selected set's voting power.

| Simulated signers | Median signatures per PFF | Blocks | Elapsed | Successful PFFs | Mean PFFs/block | PFFs/s |
| --- | --- | --- | --- | --- | --- | --- |
| 96 | 64 | 34 | 38.07 s | 5,336 | 157 | 140 |
| 50 | 33 | 38 | 38.29 s | 8,110 | 213 | 212 |

The rates use all blocks after discarding the first two in each run. Signature medians use five sampled blocks per run.

At 96 signers the measured 157 PFFs per block closely matched the size estimate of 158. At 50 signers the run averaged 213 against an estimate of 306. The experiment did not isolate the cause of the gap. These short runs do not establish sustained capacity or predict throughput at 60, 70 or 80 signers.

### What a smaller set does not change

- **Stake concentration at the top.** The validators with 1/3 of the stake stay at 6 for every candidate size.
- **The 1/3 safety threshold.** An attacker with 1/3 of the stake is not affected by the cap.
- **A fixed floor.** The entry cost moves with delegations. If fewer than `max_validators` validators have 1 TIA or more, the set has free slots again and the cost goes back to 1 TIA.
- **Spent capital.** The attacker keeps the stake, apart from slashing (2% for a double sign) and the 14-day unbonding period. Borrowed stake or a bought validator also works.
- **Bugs.** A smaller set is defense in depth. It does not fix bugs that a proposer or a validator can exploit.

## Candidate set sizes

From the 2026-12-18 snapshot, at 1 block/s. "Proposals per day" is for a validator with exactly the entry stake. Sizes assume every validator uses ML-DSA-65. The median Fibre signature count assumes validators reply in random order; the worst case assumes the smallest reply first.

| `max_validators` | 100 (today) | 90 | 80 | 70 | 60 | 50 |
| --- | --- | --- | --- | --- | --- | --- |
| Validators removed | 0 | 6 | 16 | 26 | 36 | 46 |
| Share of bonded stake removed | 0% | 0.0001% | 0.006% | 0.029% | 0.45% | 5.1% |
| Stake to enter (TIA) | 1 | 1,227 | 5,977 | 18,446 | 506,294 | 4,310,775 |
| Stake to enter (USD) | $0.24 | $300 | $1,460 | $4,500 | $124,000 | $1,050,000 |
| Proposals per day at the entry stake | ~0 | 0.2 | 1.1 | 3.4 | 93 | 830 |
| Commit per block | 322 KB | 302 KB | 269 KB | 235 KB | 202 KB | 168 KB |
| IBC client update | 690 KB | 650 KB | 580 KB | 500 KB | 430 KB | 360 KB |
| Fibre row data per blob | 4.6× | 4.4× | 4.0× | 3.7× | 3.3× | 3.1× |
| Fibre upload per 1 MiB blob, all bytes | 18.8× | 17.8× | 16.2× | 14.6× | 13.0× | 11.6× |
| Fibre signatures for 2/3, median / worst case | 64 / 91 | 60 / 85 | 53 / 75 | 47 / 65 | 40 / 55 | 33 / 45 |
| Fibre messages per block, block-size limit at the median | 158 | 168 | 190 | 215 | 252 | 306 |
| Validators with 2/3 of the stake | 24 | 24 | 24 | 24 | 24 | 21 |

- **90.** The smallest change. It fills the set, so the entry cost goes from 1 TIA to about 1,200 TIA. The size gains are small.
- **80.** Removes the 16 validators below about 6,000 TIA. The entry cost is still only a few thousand dollars.
- **70.** Removes 26 validators that hold 0.03% of the stake. The commit is 27% smaller than today, but the entry cost is still about $4,500.
- **60.** The first size past the drop between rank 60 and rank 69. The entry cost is 27 times the cost at 70, while the removed stake is still under 0.5%. Fibre upload per blob falls by 28 to 31%, and about 60% more Fibre messages fit in a block at the median. But 36 operators leave, more than a third of the set.
- **50.** The commit is about half of today, and the [50-signer run](#measured-fibre-throughput) averaged 213 PFFs per block. But 46 operators leave, 5.1% of the stake must find a new validator, and the validators with 2/3 of the stake fall from 24 to 21.

The entry cost and the number of removed operators do not grow at the same rate. From 100 to 70, the entry cost rises from 1 TIA to about $4,500: this stops 1 TIA attacks but is still cheap. Only the step from 70 to 60 makes the entry cost significant capital. Below 60, each step removes operators that hold real stake.

Questions to agree on before choosing:

1. What entry cost is enough? Is the goal to stop 1 TIA attacks (90 or less does that), or to make validator-only exploits cost significant capital (60 or less)?
2. How much do the commit and Fibre gains matter compared to the loss of operators?
3. How many operators can the set lose before Fibre capacity or operator diversity becomes a problem?

## Decision

Open. The discussion on this ADR chooses the value of `max_validators`, or decides to keep 100.

## How to make the change

`max_validators` is a field of the x/staking `Params`, and governance can change it with x/staking `MsgUpdateParams`. The param filter (`stakingParamFilter` in `app/param_filters.go`) only requires `bond_denom` and `unbonding_time` to stay unchanged. From v13 it also requires `block.max_bytes` to hold a commit from `max_validators` validators, which always passes when the value goes down. No upgrade handler writes `max_validators`, so no code change or network upgrade is needed.

Fibre needs no change either:

- Row assignment uses the validator set at the blob's height, so it follows the new set at once.
- `DefaultProtocolParams.MaxValidatorCount` (100) in `fibre/protocol_params.go` is an upper bound. It sizes the client's connection cache and gives a conservative input to `MinRowsPerValidator`, where the 148-row unique decoding bound is larger anyway. Do not lower it to the new set size. At 60 the formula would give 205 rows, and clients and servers on different releases would compute different row assignments.
- `MaxFibreValidatorSignatures` (1,000) only needs to stay at or above `max_validators`.
- x/valaddr keeps a removed validator's Fibre provider record until its unbonding ends plus a grace period, then drops it. Clients upload only to the current set.

When the proposal passes, the x/staking `EndBlocker` in the same block keeps the `max_validators` validators with the most stake. The others start unbonding. They are not jailed or slashed, their delegators can redelegate at once, and they enter the set again if their stake grows past the cutoff.

Steps:

1. Decide the size in this ADR.
2. Publish a forum post with fresh data and the validators that would leave. Tell them and their delegators at least two weeks before the vote.
3. Run the same proposal on Mocha.
4. Submit the mainnet governance proposal. `MsgUpdateParams` replaces all x/staking parameters, so the proposal must restate every other current value.

A large cut (60 or less) can be done in steps, for example 80 first and a lower value after a few months, so that delegators have time to move.

## Alternative Approaches

- **Keep 100.** No validator leaves, but the cost to enter stays at 1 TIA and the per-validator costs stay as they are.
- **A global minimum stake to enter the set.** The entry cost would no longer depend on how the stake is distributed. But it needs consensus-breaking code (v14 at the earliest), an amount in TIA does not follow the price, and it does not limit commit size. It can be combined with a lower cap later.
