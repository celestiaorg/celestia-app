# ADR 038: Post-Quantum Fibre Attestations

## Changelog

- 2026-12-08: Initial draft

## Status

Proposed

Nothing is implemented. The numbers below come from a prototype benchmark on a throwaway branch (see [Benchmark method](#benchmark-method)).

## Summary

[ADR 037](./adr-037-post-quantum-validator-consensus-keys.md) moves validator consensus keys from Ed25519 to ML-DSA-65. Fibre data-availability certificates are signatures by those same keys, carried inside every `MsgPayForFibre` (PFF). An ML-DSA-65 signature is 3,309 B instead of 64 B, and ML-DSA has no batch verification. Keeping today's layout makes PFFs **37 to 45 times larger** and ProcessProposal **5 to 11 times slower**. To stay within today's block footprint, a block could carry about 5 PFFs instead of 200.

This ADR moves certification out of user transactions and into consensus:

- The client uploads to Fibre and waits; it no longer posts a PFF.
- The proposer lists the payment promises it believes already have 2/3 of stake holding data.
- Validators attest to that list with a bitmap in their vote extension.
- The next block tallies the attestations and charges escrow.

Validators then sign **once per block for all promises instead of once per promise**. With ML-DSA-65 for validators and users alike, the prototype settles promises **1.6 to 3.4 times faster than today's Ed25519 PFFs**, and 10 to 40 times faster than ML-DSA-65 in today's layout. A block of 200 promises takes about 1 MB, against 16 to 44.5 MB for ML-DSA in today's layout.

## Glossary

- **Promise:** a Fibre `PaymentPromise`, signed by the escrow owner, committing to pay for one blob.
- **Certificate:** proof that validators holding at least 2/3 of stake stored the blob's shards. Today this is a list of validator signatures inside a PFF.
- **H:** the height whose proposer lists promises. **H+1:** the height whose block carries H's vote extensions and settles the promises.
- **Extended commit:** the precommits for H with their vote extensions, which CometBFT hands to the proposer of H+1.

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

1. Certify Fibre promises with **one vote-extension attestation per validator per block**, a bitmap over a proposer-chosen list of promises, instead of per-promise validator signatures.
2. **Retire `MsgPayForFibre`** after a migration window. Clients upload and then wait for settlement; they do not post transactions.
3. **Settle in H+1:** tally the extended commit for H in `PreBlocker`, charge escrow for promises that reached 2/3 of stake, and drop the rest.
4. **Reserve escrow on chain when a promise is listed**, so a client cannot get more promises certified than its balance covers.
5. Keep `MsgPaymentPromiseTimeout` as the safety net for promises that were uploaded but never settled.

Validator upload receipts stay, as an off-chain courtesy for fast client feedback. They never go on chain.

## Detailed Design

### Client

The client signs a promise and uploads shards exactly as today. It no longer builds or posts a PFF. It waits on a streaming settlement API on the Fibre server, `WaitForSettlement(promise_hash)`, or subscribes to `EventPayForFibre`. Settlement arrives one block after the promise is listed.

Under ADR 035 the escrow owner may hold an ML-DSA-65 or hybrid account. The promise then carries only the signature (3,309 B). The state machine reads the owner's public key from account state, so the promise does not carry it, saving 1,952 B per promise.

### Validator Fibre server

- **Held set.** The Fibre server keeps an in-memory set of the promises whose shards it stores, keyed by promise hash. It rebuilds the set from its shard store after a restart. Promises are verified once, when uploaded, against the escrow owner's key.
- **Gossip.** Validators gossip held-set summaries so the proposer can tell which promises already have 2/3 of stake holding data. Set reconciliation (Minisketch or IBLT) sends only the difference between sets. Summaries are coordination hints: they carry no signatures and are never consensus-critical.
- **Sketch bounds.** Sketch capacity is bounded per peer. A peer whose difference exceeds the bound falls back to a capped full exchange, so a peer that advertises a huge set cannot force unbounded work.

### Proposer of H: the promise list

`PrepareProposal` adds a `FibrePromiseList` to block H:

- **Contents:** the promises the proposer believes have at least 2/3 of stake holding data, capped at `MaxPayForFibreMessages` (500).
- **Order:** sorted by promise hash, with a canonical encoding, so bit *i* means the same promise to every validator.
- **Listing rule:** a promise may be listed only if its signature is valid, it is within `PaymentPromiseHeightWindow`, it has no `ProcessedPayment`, and its escrow covers the payment plus everything already reserved.

ProcessProposal checks the same rules. Listing a promise **reserves** its payment in escrow (see [Escrow and fees](#escrow-and-fees)).

### Vote extension for H

- **`ExtendVote`** returns a `FibreAttestation`: the height and a bitmap over H's promise list, with bit *i* set if the validator holds promise *i*'s shards. It must never return an error. If the held set cannot be read, it returns an all-zero bitmap. Answering "do I hold promise *i*" is an in-memory lookup, about 500 per block at most.
- **`VerifyVoteExtension` must always ACCEPT.** In celestia-core, rejecting an extension drops the whole precommit (`consensus/state.go`, `addVote`). If more than 1/3 of stake disagreed with a strict check, the height would stall. Malformed bitmaps (wrong length or height) are ignored at tally time instead.
- **Signature cost.** A vote extension carries its own signature (`Vote.ExtensionSignature`, signed over `VoteExtensionSignBytes`), separate from the precommit signature. Under ADR 037 that is **one extra ML-DSA-65 signature per validator per block**: about 324 KB for 96 validators and 337 KB for 100, however many promises the block lists.

### H+1: tally and settlement

- The proposer of H+1 includes the extended commit for H. The app verifies the extension signatures serially (`baseapp.ValidateVoteExtensions`): about 96 × 29 µs ≈ 2.8 ms at 96 validators. This grows linearly with validator count.
- `PreBlocker` tallies before any transaction runs:
  - **Power:** for each listed promise, it sums the power of validators whose bitmap has bit *i* set, using the validator set at H.
  - **Certified promises** (at least 2/3 of stake): it re-checks replay protection and the height window, charges the reserved escrow, and writes `ProcessedPayment` under the same key the timeout path uses.
  - **Promises below 2/3:** the reservation is released and the promise is dropped. A later proposer may list it again while it is still eligible.
- **Ordering against other payment paths.** Running in `PreBlocker` makes the tally win against a `MsgPaymentPromiseTimeout`, or a PFF during migration, for the same promise in the same block. The later message then finds the `ProcessedPayment` and fails, so a promise cannot be charged twice.
- **Validator-set cache.** The tally needs the validator set of one height per block, not one per promise, so the cache can shrink. Decoded keys must be deduplicated across heights before ML-DSA-65 validators are enabled.

### Escrow and fees

- **On-chain reservation.** Listing reserves the payment against the escrow's available balance. The reservation is keyed by promise hash and released when the promise settles, is dropped, or expires. This prevents certifying N promises against a balance that covers one. Reservations live at most one block plus the re-listing window, so there are at most `MaxPayForFibreMessages × window` of them.
- **Listing fee.** A listed promise pays a small fee based on its bytes in the block, even if it is not certified. Otherwise sub-quorum promises would take block space and proposer CPU for free. The fee is taken from escrow when the promise is listed.
- **Proposer reward.** The proposer that lists a promise receives a share of its payment when it settles. Without that, nobody has a selfish reason to list promises, because payments go to the shared fee collector.
- **Timeout path.** `MsgPaymentPromiseTimeout` stays. It needs no validator signatures, so its size is unaffected by ML-DSA. The settler keeps a small bounty, so someone has a reason to submit it.

### Messages

```proto
// In block H, added by the proposer. Not a user transaction.
message FibrePromiseList {
  int64 height = 1;
  repeated PaymentPromise promises = 2;  // sorted by promise hash
}

// The vote extension for H.
message FibreAttestation {
  int64 height = 1;
  bytes held_bitmap = 2;  // ceil(len(promises) / 8) bytes
}
```

`PaymentPromise` keeps its fields. When the signer has an ML-DSA-65 or hybrid account, `signer_public_key` is resolved from account state instead of being carried.

## Three scenarios compared

200 promises per block. Today's two layouts are measured with the full `ProcessProposal`; ADR 038 with the prototype described under [Benchmark method](#benchmark-method). ADR 038 uses ML-DSA-65 for both validators and users, so there is no secp256k1 row.

| Scenario | Distribution | Bytes per 200 | Cold, promises/s | Warm, promises/s |
|---|---|---:|---:|---:|
| 1. Today: Ed25519 PFF | mainnet | 0.44 MB | 15,914 | 23,764 |
| 2. ML-DSA-65, today's layout | mainnet | 16.0 MB | 3,169 | 3,779 |
| **3. ML-DSA-65 with ADR 038** | mainnet | **1.01 MB** | **34,306** | **37,828** |
| 1. Today: Ed25519 PFF | uniform 100 | 0.99 MB | 9,723 | 22,260 |
| 2. ML-DSA-65, today's layout | uniform 100 | 44.5 MB | 850 | 895 |
| **3. ML-DSA-65 with ADR 038** | uniform 100 | **1.02 MB** | **33,112** | **37,489** |

**Relative to the other scenarios:**

| | Mainnet | Uniform 100 |
|---|---:|---:|
| Scenario 3 vs scenario 2 (ML-DSA, today's layout) | 10.8× faster, 16× smaller | 39× faster, 44× smaller |
| Scenario 3 vs scenario 1 (today) | 2.2× faster cold, 1.6× warm; 2.3× larger | 3.4× faster cold, 1.7× warm; about the same size |

**Signature verifications per block of 200:**

| Scenario | Mainnet | Uniform 100 |
|---|---:|---:|
| 1. Today | 4,800 validator signatures, plus 400 secp256k1 (promise and tx) | 13,400 validator signatures, plus 400 secp256k1 |
| 2. ML-DSA, today's layout | 4,800 ML-DSA | 13,400 ML-DSA |
| 3. ADR 038 | 96 extension signatures + 200 promise signatures | 100 extension signatures + 200 promise signatures |

In scenario 3 the promise signatures are usually already verified at upload; that is the warm case.

**Where scenario 3's bytes go:**

- **Promise list:** about 3.7 KB per promise, dominated by the user's ML-DSA-65 signature.
- **Extended commit:** about 324 to 337 KB per block, almost all of it extension signatures.

### Benchmark method

- **Scenarios 1 and 2** run the full `App.ProcessProposal` on 200 PFF transactions. For scenario 2, the Fibre verification path was patched to use circl ML-DSA-65 keys, verifying signatures one by one on all cores.
- **Scenario 3** runs a prototype of the per-block state-machine work. It builds the data square over the promise list and extended commit, using the same code as `buildProposalSquare` and concurrently with execution, as ProcessProposal does. It also verifies the 200 ML-DSA-65 promise signatures in parallel (cold only), verifies every extension signature serially, tallies the bitmaps, and settles each promise through the x/fibre escrow and `ProcessedPayment` code.
- **What scenario 3 leaves out:**
  - Transaction decoding and ante checks, which no longer exist for promises.
  - `ExtendVote`.
  - The consensus reactor's own verification of extension signatures when votes arrive, about 2.8 ms per height, serially, at 96 validators. Adding the 2.8 ms to scenario 3's cold mainnet block (5.8 ms) gives about 8.6 ms, or about 23k promises/s. That is still about 1.5 times today's cold throughput.
- **Calibration:** square construction alone accounts for nearly all of scenario 2's warm time (249 µs against 265 µs per PFF), so the composed prototype is comparable with the full benchmark.

## Security and Liveness

These points come from a security review and a performance/DoS review of the first draft.

- **Liveness.** `VerifyVoteExtension` always accepts, and `ExtendVote` never fails. A missing or malformed attestation only means that validator counts for nothing in the tally; it never stalls consensus.
- **Censorship by the proposer of H.** It can leave promises off its list. That delays settlement; the next honest proposer lists them.
- **Censorship by the proposer of H+1.** It needs only extensions from more than 2/3 of stake, so it can drop extensions to push a marginal promise below 2/3. The promise is released and can be listed again. Open question 2 asks whether ProcessProposal should demand every extension the validator itself holds.
- **False attestations.** A validator that claims to hold data it does not have weakens data availability, as a false signature does today. Moving to consensus adds no punishment. A signed bitmap is attributable evidence, which makes punishment possible later (open question 3).
- **Free riding.** On-chain reservations stop a client from settling more promises than its escrow covers. The listing fee makes junk promises cost money. Listing requires a funded escrow, so unfunded promises cannot crowd the 500 slots.
- **Double charging.** The tally runs in `PreBlocker` and writes `ProcessedPayment` before any timeout transaction or PFF in the same block executes.
- **Spam in gossip.** Promises are verified before they enter a held set. Sketch capacity is bounded per peer.
- **Upgrade boundary.** The first height with vote extensions has no extended commit yet, so the first tally is empty. Attestations must be enabled in the same upgrade as, or before, the first ML-DSA-65 validator key (ADR 037).

## Migration

1. **Off-chain first.** Ship held-set gossip and the settlement API. Both are additive.
2. **On-chain machinery.** Add the promise list, vote extension, tally, reservations and fees behind a height gate that turns on vote extensions (`VoteExtensionsEnableHeight`). This upgrade must also enable ML-DSA-65 validator keys, or come before it.
3. **Dual-run window.** Keep accepting `MsgPayForFibre`, but **only with Ed25519 certificates**. Allowing ML-DSA-65 certificates in PFFs would bring back the 16 to 44 MB blocks. `ProcessedPayment` deduplication, written by the tally in `PreBlocker`, prevents double charging between the two paths.
4. **Retire PFFs.** After the window, reject `MsgPayForFibre` and remove the certificate path (`ValidatePayForFibreSignatures` and the certificate half of `preverify.go`). Keep `MsgPaymentPromiseTimeout`.

## Consequences

### Positive

- Fibre survives post-quantum validator keys without shrinking throughput. With ML-DSA-65 throughout, settling promises is faster than today's Ed25519 PFFs.
- A block's validator-signature cost no longer depends on the number of promises.
- Settlement no longer depends on the client staying online after upload.

### Negative

- **Latency:** settlement is one block later (about 0.8 s).
- **Consensus coupling:** Fibre becomes part of consensus. `ExtendVote` sits on the precommit path, and every block carries an extended commit of about 324 KB.
- **More on-chain logic:** reservations, listing fees and proposer rewards.
- **Proposer discretion:** proposers decide which promises are listed and settled. They can delay settlement but not forge it.
- **Client API change:** clients that post PFFs today must move to the settlement API.

## Open Questions

1. **Promise signature scheme.** ADR 035 leaves Fibre keys out of scope. At 3.3 KB, the user's ML-DSA-65 promise signature is now the largest per-promise cost. Should promise signing use a smaller scheme such as Falcon-512 (666 B), or a session key authorized once per escrow?
2. **Extended commit completeness.** Should ProcessProposal reject an H+1 block whose extended commit omits extensions that would change a tally outcome? This is stronger against censorship, but depends on each validator's local view.
3. **False attestation evidence.** Should a signed bitmap bit be slashable, and how would anyone prove a validator did not hold the data?
4. **Re-listing window.** How long does a sub-quorum promise stay eligible? It must stay below `PaymentPromiseHeightWindow` and the `ProcessedPayment` pruning window.
5. **Fee parameters.** Listing fee per byte, proposer share and timeout bounty.
6. **Larger validator sets.** At 300 validators, serial extension verification is about 8.7 ms per height and the extended commit about 1 MB. Should verification be parallelized in celestia-core?

## Alternatives Considered

- **Keep today's layout with ML-DSA-65.** 16 to 44.5 MB per 200 PFFs and 5 to 11 times slower ProcessProposal (scenario 2). Rejected.
- **Smaller post-quantum signatures** (Falcon / FN-DSA-512 at 666 B, ML-DSA-44 at 2,420 B). These cut the per-signature cost by up to 5 times, but the cost still grows with promises × validators, so block capacity stays several times below today. Falcon's standard (FIPS 206) is not final, and its signing needs floating point.
- **Keep Ed25519 for Fibre certificates.** Validators would hold a second, Ed25519 Fibre key. This is cheapest to build, but data-availability certificates stay forgeable by a quantum attacker while block signing is protected. Acceptable only as a stopgap if this ADR slips past ADR 037's upgrade.
- **Attestation transactions instead of vote extensions.** Validators post `MsgAttest{height, bitmap}`. The bytes are about the same, but these need fees, mempool admission and an account signature. The proposer can also drop them, and their timing is not tied to the commit. This is the fallback if vote extensions prove too invasive.
- **Per-validator Merkle batches.** Each validator signs one Merkle root over the promises it holds in a window, and each PFF carries a path into every signer's root. Validators batch differently, so their roots differ. Each PFF needs about 24 paths, about 6 KB, or about 1.3 MB per 200 promises.
- **Canonical batch root.** Every validator signs one root over a chain-defined batch, and each promise needs one path (about 256 B). This is the main design with an extra layer; the promise list already is the canonical batch.
- **Proof-based aggregation** (a SNARK or STARK proving that 2/3 signed, or lattice aggregation such as LaBRADOR). One proof per block of about 50 to 200 KB. Proving is expensive and slow, and this is still research for ML-DSA.
- **Smaller committees.** A stake-weighted sample of validators signs. This saves 2 to 4 times at a cost in security; at most an add-on.

## References

- [ADR 035: post-quantum user accounts](./adr-035-post-quantum-user-accounts.md)
- [ADR 037: post-quantum validator consensus keys](./adr-037-post-quantum-validator-consensus-keys.md)
- ML-DSA-65 in celestia-core: [celestiaorg/celestia-core#3891](https://github.com/celestiaorg/celestia-core/pull/3891), [#3892](https://github.com/celestiaorg/celestia-core/pull/3892)
- [FIPS 204 (ML-DSA)](https://csrc.nist.gov/pubs/fips/204/final)
- [PROTOCO-4036](https://linear.app/celestia/issue/PROTOCO-4036): ML-DSA signatures in x/fibre
