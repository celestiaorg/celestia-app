# ADR 038: Post-Quantum Fibre Attestations

## Changelog

- 2026-12-08: Initial draft
- 2026-12-09: Promises travel as mempool transactions; attestations are a protocol message instead of vote extensions
- 2026-12-09: After two adversarial reviews: per-validator attestation sequence, canonical encodings, stake counted at the promise height
- 2026-12-09: Attestations list promise hashes; a promise goes on chain once, when it is certified. Promise numbers and bitmaps move to a later optimisation. Old-style PFFs are switched off at the upgrade, with no dual-run window
- 2026-12-09: Removed the per-validator quota on table entries, which a client could fill to block honest promises

## Status

Proposed

Nothing is implemented. The numbers below come from a prototype benchmark on a throwaway branch (see [Benchmark method](#benchmark-method)).

## Summary

[ADR 037](./adr-037-post-quantum-validator-consensus-keys.md) moves validator consensus keys from Ed25519 to ML-DSA-65. Fibre data-availability certificates are signatures by those same keys, carried inside every `MsgPayForFibre` (PFF). An ML-DSA-65 signature is 3,309 B instead of 64 B, and ML-DSA has no batch verification. Keeping today's layout makes PFFs **37 to 45 times larger** and ProcessProposal **5 to 11 times slower**. To stay within today's block footprint, a block could carry about 5 PFFs instead of 200.

This ADR takes the validator signatures out of the PFF:

- The client uploads to Fibre as today and no longer collects validator signatures.
- Each validator sends at most one **attestation** per block: one signature over the hashes of all promises it newly holds shards for.
- The chain records which validators attested to which promise hash.
- Once a hash has 2/3 of stake, the **promise transaction** goes into a block. It carries the promise and no validator signatures. The chain charges the escrow and writes the commitment, as a PFF does today.

Validators then sign **once per block for all promises instead of once per promise**. With ML-DSA-65 for validators and users alike, the prototype settles promises **1.6 to 3.4 times faster than today's Ed25519 PFFs**, and 10 to 40 times faster than ML-DSA-65 in today's layout. A promise costs 32 B per validator instead of 3,309 B, so a block of 200 promises takes about 1.7 MB, against 16 to 44.5 MB for ML-DSA-65 in today's layout.

A promise appears on chain only when it is certified, so a node reading blocks sees the commitment exactly when the data is available, as today.

## Glossary

- **Promise:** a Fibre `PaymentPromise`, signed by the escrow owner, committing to pay for one blob.
- **Certificate:** proof that validators holding at least 2/3 of stake stored the blob's shards. Today this is a list of validator signatures inside a PFF.
- **Attestation:** a validator's signed list of promise hashes it holds shards for.
- **Attestation table:** chain state that records, per promise hash, which validators attested to it.
- **Promise transaction:** a `MsgSubmitPaymentPromise` carrying one promise and nothing else. It has no validator signatures, no account signature and no gas fee.
- **Promise height:** the `height` field of the promise. Shards are assigned to validators by their stake at this height.

## Context

### How Fibre certifies data today

1. The client signs a promise with its escrow key and uploads shards and the promise to every validator's Fibre server (`fibre/client_upload.go`).
2. Each validator that stores its shard returns an Ed25519 signature over the promise sign bytes. The client collects signatures until it reaches 2/3 of stake (`fibre/validator/signature_set.go`).
3. The client posts a PFF with the promise and a positional list of validator signatures, empty for validators that did not sign (`proto/celestia/fibre/v1/tx.proto`).
4. The state machine batch-verifies the Ed25519 quorum on all cores, caches the result (`x/fibre/keeper/preverify.go`), charges the escrow and records a `ProcessedPayment` (`x/fibre/keeper/msg_server.go`). Validator public keys come from staking historical info, not from the message.

### What ML-DSA-65 does to this layout

ADR 037 notes that once a single validator uses ML-DSA-65, every Fibre certificate fails until x/fibre supports the key type ([PROTOCO-4036](https://linear.app/celestia/issue/PROTOCO-4036)). Supporting it in today's layout is possible, but expensive. We benchmarked the full `ProcessProposal` on a block of 200 PFFs:

- **Hardware:** Apple M5 Pro, 18 cores.
- **Stake distributions:** a mainnet snapshot at height 16,624,023 (96 validators; the top 24 hold 2/3) and a uniform set of 100 validators (67 needed).
- **Cache states:** "cold" means the signature cache is empty, as for a block whose transactions this node never saw. "Warm" means everything was already verified in CheckTx.

**Size.** One signature entry grows from 66 B to 3,312 B on the wire.

| Per block of 200 PFFs | Ed25519 (today) | ML-DSA-65, today's layout |
|---|---:|---:|
| Mainnet distribution | 0.44 MB | 16.0 MB |
| Uniform 100 | 0.99 MB | 44.5 MB |

44.5 MB does not fit a 256-wide square (32 MiB raw).

**CPU.** ProcessProposal throughput drops 5 to 11 times. Two costs add up:

- **Signature verification:** each PFF carries 24 to 67 ML-DSA-65 signatures that cannot be batch-verified. A single ML-DSA-65 verification takes 29 µs against 17.5 µs for Ed25519, and the Ed25519 path is much faster still in batches.
- **Erasure coding:** the 16 to 44.5 MB of signatures force a 512-wide square. A CPU profile of the warm case is dominated by Reed-Solomon extension and data-root hashing.

**Secondary costs:**

- A decoded circl ML-DSA-65 public key holds its expanded matrix, about 38 KB against 32 B for Ed25519. The per-height validator-set cache (`validatorSetCacheSize = 1664`) could reach about 6 GB in the worst case.
- Tx-size gas grows from about 50k to 0.8 to 2.2 million per PFF.

The root cause is structural. Every PFF re-ships a full quorum of per-validator signatures through the mempool and into the erasure-coded data square, although the same validators sign every promise. Smaller signature schemes do not change that: Falcon-512 (666 B) or ML-DSA-44 (2,420 B) still leave the cost proportional to promises × validators.

## Decision

1. Certify Fibre promises with **attestations that cover many promises at once**, at most one per validator per block, instead of per-promise validator signatures.
2. An attestation names promises by **hash**. Naming them by number with bitmaps is smaller but needs more machinery; it is kept as a [later optimisation](#optimisation-promise-numbers-and-bitmaps).
3. **A promise goes on chain once, when it is certified.** The promise transaction is valid in a block only when the attestation table shows 2/3 of stake for its hash, or when the promise has timed out.
4. Carry attestations and promise transactions as **protocol transactions through the mempool**, without gas fees.
5. **Count stake at the promise height**, as today's certificate check does.
6. **Switch off PFFs with validator signatures in the same upgrade.** There is no period where both paths work. `MsgPaymentPromiseTimeout` is replaced by the timeout rule for promise transactions.

Validator upload receipts stay, as an off-chain courtesy for fast client feedback. They never go on chain.

## Detailed Design

### Lifecycle

1. **Upload.** The client signs a promise and uploads shards and the promise to every validator's Fibre server, as today.
2. **Attest.** A validator that stored its shard adds the promise hash to its next attestation. It does not wait for anything on chain.
3. **Record.** Attestations are included in blocks. The chain records each validator against each hash in the attestation table.
4. **Promise transaction.** When a Fibre server sees 2/3 of stake recorded for a promise it holds, it hands the promise transaction to its node's mempool. The client does not have to do anything after the upload.
5. **Certified.** A proposer includes the promise transaction. The chain verifies the user's signature and the table, charges the escrow, records the payment and writes the commitment. Normally this is two blocks after the upload reached 2/3 of stake.
6. **Timeout.** A promise that never reaches 2/3 becomes valid once it is older than `PaymentPromiseTimeout`. A Fibre server that holds it submits the promise transaction then. It is charged and recorded as **paid but not certified**, and no commitment is written.

### Attestations

- **Contents.** The validator's address, its attestation sequence, and a sorted list of 32-byte promise hashes.
- **Sequence.** The chain keeps a counter per validator. An attestation is valid only if it carries the next value, and the counter advances when it is included. An attestation therefore can be included exactly once, and the mempool orders a validator's attestations like an account's transactions.
- **New hashes only.** An attestation carries hashes the chain has not recorded for this validator yet. When more promises are waiting than fit, a Fibre server fills its attestation fairly across escrows. A validator with nothing new sends nothing, and it need not attest to a promise that already has 2/3. If an attestation is not included or is dropped, the validator signs a new one with the sequence the chain expects, covering every hash not yet recorded.
- **Signature.** One signature over a domain-separated encoding of chain ID, validator address, sequence and the hashes.
- **Admission.** The signer is in the current validator set; the signature verifies; the sequence is the validator's next; the block contains no other attestation from that validator; the hashes are sorted and unique; the count is within the cap; and at least one hash is not yet recorded for this validator.
- **Limits.** At most one attestation per validator per block, and at most `MaxAttestedHashes` hashes in one attestation. Both are block validity rules. `MaxAttestedHashes` is set close to `MaxPayForFibreMessages`, so promises cannot enter the table faster than blocks can settle them. An attestation takes about 3.4 KB for the signature plus 32 B per hash.
- **Inclusion.** Attestations get the highest mempool priority, are placed before all other transactions, and do not count against the per-block message limit. A proposer never waits for them.

### Attestation table

- **Entry.** Promise hash, a bitmap of the validators that attested, and the height of the first attestation.
- **Unverified hashes.** The chain cannot tell whether a hash belongs to a real promise, because it has not seen the promise yet. Such a hash can never be charged or certified; it only occupies an entry. Two rules bound the table:
  - **Expiry.** An entry is removed a fixed number of blocks after its first attestation, whether or not the promise settled. The timeout branch does not read the table, so the expiry is independent of `PaymentPromiseTimeout` and can be short, for example 5 to 10 minutes. At 500 hashes per block that bounds the table at about 375,000 entries, roughly 20 MB.
  - **Cap.** A validator adds at most `MaxAttestedHashes` hashes per block.

  Every entry was signed by the validators in its bitmap, so a validator that fills the table with hashes of promises that never appear is identifiable. There is no per-validator limit on live entries: a client could fill such a limit with promises sent to one validator each, and block honest promises.
- **After expiry.** A hash whose entry has expired counts as new again, so validators that still hold the shard may attest to it again. An upload that takes longer than the expiry therefore needs its attestations repeated.
- **Settled entries stay until expiry.** Validators that attest after the promise settled are still recorded. Their attestations stay valid, and the record of who held the data is complete.

### Promise transactions

- **Validity, in CheckTx and in a block.** A promise transaction is valid on one of two branches. On both, the promise signature must verify against the escrow owner's key, the chain ID and creation-time checks of today apply, and the promise must have no `ProcessedPayment`.
  - **Certified branch.** The attestation table holds 2/3 of stake for the promise hash. The promise must not be expired and must be within `PaymentPromiseHeightWindow`, and the escrow balance must cover the payment, counting promises earlier in the same block. These are the checks a PFF passes today.
  - **Timeout branch.** The promise is older than `PaymentPromiseTimeout`. The expiry and height-window checks do not apply, and the escrow needs only a positive balance; the chain charges what is there. These are the checks `MsgPaymentPromiseTimeout` passes today.
  - If both hold, the certified branch applies.
- **Stake.** The chain sums the power, in the validator set at the promise height, of the validators recorded for the hash. The threshold is 2/3 of total power at that height. Only powers are needed for old heights, not decoded public keys, so this cache is small.
- **Effect.** The escrow is charged and a `ProcessedPayment` is written, exactly once per promise. With 2/3 the payment is marked certified and the commitment is written to the blob's namespace as for a PFF today. On the timeout branch it is marked not certified and no commitment is written.
- **No account checks.** The transaction has no account signature, sequence or gas fee, and must carry no memo, fee or extension options. The transaction bytes must be the canonical encoding of the promise; a node re-encodes the message and rejects a transaction whose bytes differ.
- **The mempool holds only promises that can be included.** A promise is rejected by CheckTx until it has 2/3 or has timed out, so the mempool cannot be filled with promises nobody stored. A node also counts the promises of one escrow waiting in its mempool against that escrow's balance; this is local policy.
- **Priority.** Certified promises go ahead of timed-out ones, so a wave of timeouts cannot delay certification. Within a branch the priority is payment per byte of the transaction. The payment is a fixed function of the blob size, so a client cannot bid above the price.
- **Limit.** At most `MaxPayForFibreMessages` promise transactions per block, a block validity rule as today. Today's value of 500 was set by the cost of verifying dozens of signatures per PFF. A promise transaction needs one signature check, so the limit can rise; the value should come from a benchmark of this design.
- **Escrow rules are unchanged.** There are no on-chain reservations. A client that signs more promises than its escrow covers has the later ones rejected, and validators guard against that locally, as today.

Under ADR 035 the escrow owner may hold an ML-DSA-65 or hybrid account. The promise then carries only the signature (3,309 B). The state machine reads the owner's public key from account state, so the promise does not carry it, saving 1,952 B per promise.

### Fibre server triggers

A Fibre server submits promise transactions for the promises it holds. It does not scan them; it reacts to two events.

- **2/3 reached.** Each committed block shows which hashes received new attestations. For those it holds, the server checks the recorded stake and submits the promise transaction when it reaches 2/3.
- **Timeout.** The server keeps its unsettled promises in a queue ordered by creation time. When the oldest passes `PaymentPromiseTimeout` without a `ProcessedPayment`, the server submits it.

Every server that holds the promise submits the same bytes, so the mempool keeps one copy. A promise leaves the server's queue when the chain records it as settled.

### Certified and not certified

Only a certified settlement is a data-availability certificate. A promise settled on the timeout branch is **paid but not certified**: the client signed a promise to pay, so it pays, but the chain makes no claim that the data is available, and no commitment is written. The event and the `ProcessedPayment` record carry the flag.

This is today's timeout with two differences: the transaction needs no gas, and Fibre servers submit it automatically. Today nothing submits timeouts, so an upload that never reaches 2/3 is in practice free. Here it is charged in full. See open question 3.

### Mempool integration

The mempool was built for transactions with an account signer, so three points need work. All need a small prototype before the design is final.

- **Stand-in signer.** celestia-core's mempool disconnects a peer that announces a transaction without a signer, and asks the app for the signer's expected sequence before fetching a transaction. CheckTx therefore returns a stand-in signer: the promise hash for a promise transaction, with sequence 0, and the validator address for an attestation, with the validator's attestation sequence. The app must answer the mempool's sequence query for stand-in signers from Fibre state. Stand-in signers carry a prefix so they cannot be read as account addresses.
- **Expiry.** The mempool drops transactions after `MempoolTTLNumBlocks` (117 blocks, about 94 s). A Fibre server submits a dropped promise transaction again.
- **Recheck.** After each block the mempool rechecks what it still holds. The recheck must reuse cached signature results. Recheck runs inside commit, so its cost has to be measured.

### Client

The client signs a promise and uploads shards exactly as today. It no longer collects validator signatures or posts a PFF. It learns of settlement, and whether it is certified, from a streaming API on the Fibre server, `WaitForSettlement(promise_hash)`, or from the chain's settlement event.

### Messages

```proto
// A protocol transaction, at most one per validator per block.
message MsgFibreAttestation {
  bytes validator_address = 1;
  uint64 sequence = 2;                // the validator's next attestation sequence
  repeated bytes promise_hashes = 3;  // 32 bytes each, sorted, unique
  bytes signature = 4;
}

// A promise transaction. No signers, no fee.
message MsgSubmitPaymentPromise {
  PaymentPromise promise = 1;
}
```

`PaymentPromise` keeps its fields. When the signer has an ML-DSA-65 or hybrid account, `signer_public_key` is resolved from account state instead of being carried.

## Size

Bytes in a block, for 100 validators with equal stake, when every validator attests to every promise. A promise transaction is about 3.5 KB and an attestation signature about 3.4 KB. The table is arithmetic from those sizes.

| Promises per block | Promise transactions | Attestation signatures | Hashes | **Total** | ML-DSA-65 in today's layout |
|---:|---:|---:|---:|---:|---:|
| 200 | 0.7 MB | 0.34 MB | 0.64 MB | **1.7 MB** | 44.5 MB |
| 2,000 | 7 MB | 0.34 MB | 6.4 MB | **13.7 MB** | 445 MB |
| 10,000 | 35 MB | 0.34 MB | 64 MB | **99 MB** | 2.2 GB |

- **Per promise:** about 6.7 KB, half of it the user's signature and half the hashes (32 B × 100 validators).
- **Capacity:** a 32 MiB block filled with Fibre data holds about 4,700 promises.
- **Mainnet stake:** 24 validators hold 2/3. If a block carries only the attestations needed, a promise costs about 4.3 KB and a block holds about 7,400.
- **Growth with validators:** the hash cost is proportional to the number of validators.

Each certified promise also writes its commitment to the namespace, as a PFF does today. That cost is not in the table.

## Three scenarios compared

200 promises per block. Today's two layouts are measured with the full `ProcessProposal`; ADR 038 with the prototype described under [Benchmark method](#benchmark-method). ADR 038 uses ML-DSA-65 for both validators and users, so there is no secp256k1 row.

| Scenario | Distribution | Bytes per 200 | Cold, promises/s | Warm, promises/s |
|---|---|---:|---:|---:|
| 1. Today: Ed25519 PFF | mainnet | 0.44 MB | 15,914 | 23,764 |
| 2. ML-DSA-65, today's layout | mainnet | 16.0 MB | 3,169 | 3,779 |
| **3. ML-DSA-65 with ADR 038** | mainnet | **1.6 MB** | **34,306** | **37,828** |
| 1. Today: Ed25519 PFF | uniform 100 | 0.99 MB | 9,723 | 22,260 |
| 2. ML-DSA-65, today's layout | uniform 100 | 44.5 MB | 850 | 895 |
| **3. ML-DSA-65 with ADR 038** | uniform 100 | **1.7 MB** | **33,112** | **37,489** |

**Relative to the other scenarios:**

| | Mainnet | Uniform 100 |
|---|---:|---:|
| Scenario 3 vs scenario 2 (ML-DSA, today's layout) | 10.8× faster, 10× smaller | 39× faster, 27× smaller |
| Scenario 3 vs scenario 1 (today) | 2.2× faster cold, 1.6× warm; 3.7× larger | 3.4× faster cold, 1.7× warm; 1.7× larger |

**Basis of scenario 3's throughput.** The prototype carried the attestations as bitmaps, about 1.0 MB per block, where this design carries hashes, 1.6 to 1.7 MB. The signatures to verify are the same: one per validator and one per promise. By our estimate both sizes fit the same 64-wide data square, and square construction is the dominant cost, so the throughput is expected to carry over. The benchmark will be re-run on this design.

**Signature verifications per block of 200:**

| Scenario | Mainnet | Uniform 100 |
|---|---:|---:|
| 1. Today | 4,800 validator signatures, plus 400 secp256k1 (promise and tx) | 13,400 validator signatures, plus 400 secp256k1 |
| 2. ML-DSA, today's layout | 4,800 ML-DSA | 13,400 ML-DSA |
| 3. ADR 038 | 96 attestation signatures + 200 promise signatures | 100 attestation signatures + 200 promise signatures |

In scenario 3 both kinds of signature are usually already verified in CheckTx; that is the warm case.

### Benchmark method

- **Scenarios 1 and 2** run the full `App.ProcessProposal` on 200 PFF transactions. For scenario 2, the Fibre verification path was patched to use circl ML-DSA-65 keys, verifying signatures one by one on all cores.
- **Scenario 3** runs a prototype of the per-block state-machine work, built for the bitmap variant. It builds the data square over 200 promises and one signed bitmap per validator, using the same code as `buildProposalSquare` and concurrently with execution, as ProcessProposal does. It also verifies the 200 ML-DSA-65 promise signatures in parallel (cold only), verifies every bitmap signature serially, tallies the bitmaps, and settles each promise through the x/fibre escrow and `ProcessedPayment` code.
- **What differs in this design and is not measured:**

  | Difference | Expected effect |
  |---|---|
  | About 0.6 MB of hashes per 200 promises | More data to hash; the data square is expected to stay 64 wide |
  | Attestation table: one write per hash per attestation | Slower: about 19,000 small writes per block for 200 promises and 96 validators, unless batched per hash |
  | Decoding and admission of about 300 protocol transactions per block | Slower, a few microseconds each |
  | Stake looked up at each promise's height | Slower, under a millisecond with a warm cache of powers |
  | Attestation signatures verified in parallel instead of serially | Faster, up to 2.8 ms per block at 96 validators |
  | CheckTx and recheck of promises and attestations | CheckTx is off the block path; recheck runs inside commit |

- **Calibration:** square construction alone accounts for nearly all of scenario 2's warm time (249 µs against 265 µs per PFF), so the composed prototype is comparable with the full benchmark.

A full `ProcessProposal` benchmark of this design will confirm these numbers and set `MaxPayForFibreMessages`.

## Security and Liveness

Earlier revisions went through a security review, a performance/DoS review and two adversarial reviews. The table lists the scenarios that apply to this design. This revision has not been reviewed yet.

| Who | What they do | Effect | Why it is acceptable, or how it is prevented | Status |
|---|---|---|---|---|
| Validator | Attests to a promise without holding the shard | A promise can be certified with less than 2/3 really holding data | Same trust as a false signature today; needs more than 1/3 of stake to matter; the attestation is signed and attributable | Open (question 2) |
| Validator | Never attests, or attests late | Certification is delayed, or the promise is charged at timeout without being certified | Same outcome as refusing to sign today | Accepted (question 3) |
| Validator | Attests to hashes of promises that do not exist | Attestation table and block space | Cap per attestation and expiry; entries are signed. Nodes could also drop attestations for promises they have not seen; see open question 5 | Accepted |
| Client | Sends a different set of promises to each validator, backed by one escrow | Each validator attests alone; one set is paid at the timeout and the others are not. Up to 100 times more attestation data than is paid for | Each validator checks the escrow against the promises it has seen, as today. Fibre servers fill attestations fairly across escrows, so one escrow cannot crowd out others | Accepted |
| Validator | Sends an oversized attestation, or many of them | Free block space, or a full mempool | Hash cap; one per validator per block; the sequence allows one next attestation at a time | Solved |
| Proposer | Leaves attestations or promise transactions out | Certification is delayed | Any later proposer can include them | Accepted |
| Client | Signs more promises than its escrow covers | Validators store shards that are never paid | Later promises fail at inclusion; validators guard locally. Same as today | Accepted |
| Client | Floods the mempool with promise transactions | None | A promise is admitted only with 2/3 of stake attested or after its timeout | Solved |
| Client | Uploads to just under 2/3 of stake, many times | Table entries and validator storage until the timeout | Table entries expire after minutes; storage is bounded by each validator's budget, as today; every promise is charged in full at the timeout | Solved |
| Anyone | Submits someone else's promise | The owner is charged once | Valid only with 2/3 attested or after timeout, as the owner agreed by signing | Solved |
| Anyone | Replays an old attestation | None | The sequence makes an attestation valid once | Solved |
| Anyone | Re-wraps a promise or an attestation in a padded transaction | Free block space | Only the canonical encoding is valid | Solved |
| Anyone | Gets a promise charged twice | Double payment | `ProcessedPayment`, as today | Solved |
| Anyone | Moves stake between the promise height and certification | A tally that no longer matches shard assignment | Stake is counted at the promise height | Solved |

**Liveness.** Nothing in this design sits in the voting path. A missing, late or invalid attestation delays certification of some promises; it cannot stall or slow block production.

**What nobody can do.** Get a promise certified without attestations from 2/3 of stake and the user's promise signature, or charge an escrow for a promise its owner did not sign.

### Known limits

- **Validators that left the active set.** Stake is counted at the promise height, but only a current validator can attest. A validator that left the set since then still counts toward the threshold and cannot contribute.
- **No bidding.** Promise priority follows the fixed price, so clients cannot outbid each other when more promises compete than fit in a block.

### Out of scope

- **Validator key rotation.** Fibre looks validators up by consensus address. Rotating a consensus key under ADR 037 breaks that lookup today, with or without this ADR. It needs its own design.
- **Verifying certification from outside.** How rollups and light clients verify a certificate is a question for celestia-node. In this design the block contains the same thing as today, a transaction with the commitment, minus the validator signatures.

## Migration

1. **Off-chain first.** Ship the settlement API on the Fibre server. It is additive.
2. **One upgrade.** At a gated height the chain starts accepting attestations and promise transactions and stops accepting `MsgPayForFibre` with validator signatures and `MsgPaymentPromiseTimeout`. This upgrade must also enable ML-DSA-65 validator keys, or come before it.
3. **Promises in flight.** A promise signed before the upgrade settles through the new path: validators attest to it and the promise transaction is included.
4. **Remove the certificate path** (`ValidatePayForFibreSignatures` and the certificate half of `preverify.go`).

There is no dual-run window. Tools that read PFFs with validator signatures stop working at the upgrade; Fibre has no such users today.

## Consequences

### Positive

- Fibre survives post-quantum validator keys without shrinking throughput. With ML-DSA-65 throughout, the prototype settles promises faster than today's Ed25519 PFFs, and a block of 200 promises takes 1.7 MB instead of 16 to 44.5 MB.
- A block's validator-signature cost no longer depends on the number of promises.
- A promise appears on chain when it is certified, so readers see what they see today.
- The client does not collect signatures or post transactions, and need not stay online after the upload.
- No change to consensus voting or remote signers, and no cost in blocks without Fibre activity.
- A Fibre fault can delay certification but cannot affect block production.

### Negative

- **Bytes still grow with promises × validators,** at 32 B instead of 3,309 B. A block is 1.7 to 3.7 times larger than with today's Ed25519 PFFs.
- **Latency:** certification normally arrives two blocks after the upload reaches 2/3 of stake.
- **New state:** the attestation table.
- **New transaction kinds:** two protocol transactions without fees or account signatures need a mempool integration that is not yet prototyped.
- **Client API change:** clients stop collecting signatures and wait for settlement instead.

## Open Questions

1. **Promise signature scheme.** ADR 035 leaves Fibre keys out of scope. The user's 3.3 KB ML-DSA-65 signature is half of a promise's cost. Should promise signing use a smaller scheme such as Falcon-512 (666 B), or a session key authorized once per escrow?
2. **False attestation evidence.** Should an attestation be slashable, and how would anyone prove a validator did not hold the data?
3. **Payment without certification.** With gas-free timeouts, an uncertified promise will be charged in practice, which is rare today. Validators are paid whether or not they attested. Should payment go only to validators recorded in the attestation table, and should `PaymentPromiseTimeout` (one hour today) change?
4. **Hash width.** 16-byte prefixes would halve the hash cost. Is that safe against a client that grinds promises to collide with another promise's prefix?
5. **Table limits.** The entry expiry, and whether nodes should drop attestations that name promises they have not seen. That filter needs promises to spread between validators before certification, and no change to chain rules, so it can be added later.
6. **Attestation key.** The consensus key, as Fibre servers use today, or a separately registered Fibre key? A separate key keeps the consensus key out of the Fibre signing path and fits delegating the Fibre server to a third party.
7. **Mempool prototype.** Confirm the stand-in signer, the sequence query, resubmission, recheck cost and the priority scale against ordinary transactions.
8. **When to adopt bitmaps.** See the next section.

## Optimisation: promise numbers and bitmaps

Naming a promise by a 32-byte hash costs 32 B per validator. Naming it by a number costs one bit. An earlier revision of this ADR was built on that, and the prototype measured it.

### How it works

- A promise transaction is included **before** certification. The promise becomes pending on chain and gets a running number.
- An attestation carries ranges of promise numbers with a bitmap per range, instead of hashes.
- At 2/3 of stake the chain marks the promise certified and charges the escrow. A promise still pending at a deadline is charged without certification.

### What it saves

| Promises per block | This ADR (hashes) | With numbers and bitmaps |
|---:|---:|---:|
| 200 | 1.7 MB | 1.0 MB |
| 2,000 | 13.7 MB | 7.4 MB |
| 10,000 | 99 MB | 35.5 MB |

A 32 MiB block holds about 9,000 promises instead of 4,700, and the cost per promise no longer grows with the number of validators.

### What it adds

- Pending promises in chain state, with a deadline queue and settlement by the chain itself.
- On-chain reservations of escrow for pending promises, and a rule that no other path can spend them.
- A canonical encoding for ranges and bitmaps, with bounds on the numbers.
- A limit on settlements per block, because one attestation can complete many promises.
- A way for readers to see certification: the promise is on chain before it is certified, so the commitment must be written separately when it certifies.

### When to adopt it

When Fibre needs more than a few thousand promises per block, or when the validator set grows enough that 32 B per validator per promise becomes the main cost. The attestation transport, the sequence and the mempool integration are the same in both variants.

## Transport option: vote extensions

The first draft of this ADR carried attestations in CometBFT vote extensions instead of mempool transactions. The attestation table and the promise transaction are the same in both variants; only the way an attestation reaches the chain differs. If vote extensions become available on Celestia for another reason, this transport can replace the mempool one without changing the rest.

### How it would work

- `ExtendVote` returns the hashes the validator has not attested to yet. They ride on the validator's precommit.
- `VerifyVoteExtension` must always accept. In celestia-core a rejected extension drops the whole precommit (`consensus/state.go`, `addVote`), so a strict check could stall a height. Malformed lists are ignored at tally time instead.
- CometBFT hands the extended commit only to the next proposer. The app must put it into the block as a transaction in PrepareProposal and verify it in ProcessProposal.

### What it gives

- Every commit comes with attestations from more than 2/3 of stake, so no proposer can be short of them.
- No attestation transactions in the mempool, and no per-validator sequence.

### What it costs

| Cost | Detail |
|---|---|
| Never enabled on Celestia | celestia-core carries the code from CometBFT 0.38.17. It needs an audit against later upstream fixes, and testing with our propagation, pacing, blocksync and state-sync changes |
| Remote signers | Every validator's signer must sign extensions, with ML-DSA-65 keys |
| Vote size | Every precommit carries a second ML-DSA-65 signature (about 3.3 KB) and the hash list, also in blocks without Fibre promises |
| Coupling | Fibre code sits in the voting path |
| Proposer discretion stays | The next proposer can still drop extensions down to 2/3 of stake |

**When to switch.** If the audit and tests above are done anyway, or if late attestations turn out to delay certification often in practice.

## Alternatives Considered

- **Keep today's layout with ML-DSA-65.** 16 to 44.5 MB per 200 PFFs and 5 to 11 times slower ProcessProposal (scenario 2). Rejected.
- **Promise numbers and bitmaps as the main design.** Smaller, but needs pending promises, reservations and a deadline queue. Kept as an [optimisation](#optimisation-promise-numbers-and-bitmaps).
- **Vote extensions for attestations.** See [Transport option: vote extensions](#transport-option-vote-extensions).
- **Including only the attestations needed for 2/3.** A proposer could leave out attestations once 2/3 is reached, or smaller validators could wait a block before attesting. On mainnet stake this cuts a block of 200 promises from 1.6 MB to about 0.95 MB. Not taken for now: the first needs an extra validity rule and makes the skipped validators re-sign every block, and the second delays certification when a large validator is down.
- **A fee-paying promise transaction signed by the client.** Today's PFF with the signatures removed. It needs no stand-in signer, but the client must stay online, watch the attestation table and pay gas, and a validator cannot submit it for the client.
- **Held-set gossip with set reconciliation.** The first draft had validators exchange sketches of the promises they hold, so a proposer could tell which have 2/3. The attestation table on chain gives the same answer.
- **Direct delivery of attestations.** Validators push attestations to the next proposers, or proposers pull them from Fibre servers. This is faster than mempool gossip but needs validator-to-validator connections and its own DoS limits. Possible later as an optimisation.
- **Smaller post-quantum signatures** (Falcon / FN-DSA-512 at 666 B, ML-DSA-44 at 2,420 B). These cut the per-signature cost by up to 5 times, but every PFF still carries a quorum of signatures, so block capacity stays several times below today. Falcon's standard (FIPS 206) is not final, and its signing needs floating point.
- **Keep Ed25519 for Fibre certificates.** Validators would hold a second, Ed25519 Fibre key. This is cheapest to build, but data-availability certificates stay forgeable by a quantum attacker while block signing is protected. Acceptable only as a stopgap if this ADR slips past ADR 037's upgrade.
- **Per-validator Merkle batches.** Each validator signs one Merkle root over the promises it holds in a window, and each PFF carries a path into every signer's root. Each PFF needs about 24 paths, about 6 KB, on mainnet stake. That is more than 32 B per validator.
- **Proof-based aggregation** (a SNARK or STARK proving that 2/3 signed, or lattice aggregation such as LaBRADOR). One proof per block of about 50 to 200 KB. Proving is expensive and slow, and this is still research for ML-DSA.
- **Smaller committees.** A stake-weighted sample of validators signs. This saves 2 to 4 times at a cost in security; at most an add-on.

## References

- [ADR 035: post-quantum user accounts](./adr-035-post-quantum-user-accounts.md)
- [ADR 037: post-quantum validator consensus keys](./adr-037-post-quantum-validator-consensus-keys.md)
- ML-DSA-65 in celestia-core: [celestiaorg/celestia-core#3891](https://github.com/celestiaorg/celestia-core/pull/3891), [#3892](https://github.com/celestiaorg/celestia-core/pull/3892)
- [FIPS 204 (ML-DSA)](https://csrc.nist.gov/pubs/fips/204/final)
- [PROTOCO-4036](https://linear.app/celestia/issue/PROTOCO-4036): ML-DSA signatures in x/fibre
