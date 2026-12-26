# ADR 036: ZK Recovery of Frozen ECDSA Accounts

## Changelog

- 2026-12-04: Initial draft

## Status

Proposed / Deferred

This ADR records a design so that wallets, users and later implementers can plan for it. Deployment is deliberately deferred: the recovery path adds protocol complexity, and the proof systems it depends on are changing quickly. The intent is to ship it only when a freeze of ECDSA accounts is imminent. The roadmap places it in celestia-app v15 (estimated Q3 2027). Nothing described here is implemented.

## Summary

A cryptographically relevant quantum computer (CRQC) can compute the secp256k1 private key of any account whose public key it has seen. Before that happens, governance can freeze ECDSA accounts ([PROTOCO-4049](https://linear.app/celestia/issue/PROTOCO-4049), v14). Users who did not migrate to an ML-DSA or hybrid account in time ([PROTOCO-4020](https://linear.app/celestia/issue/PROTOCO-4020), v13) would then lose access to their funds.

This ADR proposes `MsgRecoverFrozenAccount`. It carries a post-quantum zero-knowledge proof (a hash-based STARK) that the sender knows the BIP-39 seed from which the frozen account's key was derived with BIP-32. The proof is bound to a new post-quantum destination address and to the chain. A valid message moves the frozen account's balances and delegations to the destination.

## Glossary

- **CRQC:** a quantum computer that can run Shor's algorithm on 256-bit elliptic curves.
- **Frozen account:** an account with a secp256k1 (or secp256r1) public key, or an address that hashes from one, whose transactions the v14 freeze decorator rejects.
- **Seed:** the 64-byte BIP-39 seed `S = PBKDF2-HMAC-SHA512(mnemonic, "mnemonic" || passphrase, 2048, 64)`.
- **Mnemonic:** the 12 or 24 BIP-39 words the user wrote down.
- **Cosmos path:** the BIP-44 path `m/44'/118'/a'/c/i`. The default in the Cosmos SDK keyring and most wallets is `m/44'/118'/0'/0/0`.
- **PQ destination:** an account controlled by an ML-DSA-65 key or a hybrid multisig (PROTOCO-4020).
- **Exposed public key:** a public key that an attacker can learn. This includes keys stored in Celestia state and keys revealed on any other chain that uses the same key.

## Context

### The freeze leaves funds stranded

PROTOCO-4020 adds ML-DSA-65 and hybrid accounts in v13 and asks users to move to them. PROTOCO-4049 adds, in v14, an ante decorator that governance can turn on to reject transactions from ECDSA accounts. The freeze protects funds from a CRQC, but it also locks out every legitimate owner who has not migrated: dormant holders, lost-and-found wallets, vesting accounts, and users who missed the announcements. Some of these accounts hold large balances or delegations.

### What a CRQC can and cannot do

A CRQC breaks the elliptic-curve discrete logarithm problem. For any exposed secp256k1 public key, it can compute the private key and sign as the owner. It gives only a quadratic (Grover) speedup against hash functions, and Grover's algorithm does not parallelize well.

Most Cosmos keys come from a BIP-39 mnemonic through BIP-32 derivation:

```text
mnemonic --PBKDF2-HMAC-SHA512 (2048 rounds)--> seed S (64 B)
S --HMAC-SHA512("Bitcoin seed")--> (k_m, c_m)               master key and chain code
(k, c) --HMAC-SHA512(c, 0x00 || k || i)   --> hardened child    (44', 118', a')
(k, c) --HMAC-SHA512(c, serP(k*G) || i)  --> non-hardened child (c, i)
child key = parse256(IL) + k mod n, child chain code = IR
```

The seed is never published. Only the leaf public key `K_i` appears on chain, and only after the account sends its first transaction. Recovering `S` from `K_i` requires inverting HMAC-SHA512 (and, for the mnemonic, PBKDF2). A CRQC cannot do this in practice. So knowledge of `S` separates the legitimate owner from a quantum attacker, even after the attacker has the leaf private key.

### Precedent in this repository

`x/zkism` already verifies SP1 proofs on chain. Those proofs are wrapped in Groth16 over BN254 (`x/zkism/types/verifier.go`). That is fine for its purpose, but it is not post-quantum: a CRQC breaks the pairing-based assumptions and can forge Groth16 proofs. This ADR needs a different verifier.

## Threat Model

### Attacker capabilities

The attacker:

1. Has a CRQC and can compute the private key for any exposed secp256k1 or secp256r1 public key, at any time after it becomes available. We assume the CRQC is fast enough to do this while a transaction is in the mempool.
2. Sees all chain state, all mempool traffic, and the state of other chains that share keys with Celestia (every Cosmos chain that uses coin type 118).
3. May know extended public keys (xpubs) that users exported to watch-only wallets, portfolio trackers or exchanges.
4. Can submit any transaction, including copies of other users' transactions with changed fields, and can try to front-run them.
5. Cannot invert SHA-512, HMAC-SHA512 or PBKDF2, and cannot find collisions in them. Grover search over a 128-bit mnemonic space needs about 2^64 sequential evaluations of PBKDF2 plus BIP-32 inside a quantum circuit. We treat this as out of reach, but note it in Open Questions.
6. Cannot break the hash functions or the field used by the STARK.

### Consequences for the statement

- **Leaf private keys prove nothing.** The attacker has them.
- **Extended private keys below a hardened level prove nothing.** If an account xpub `(K, c)` at `m/44'/118'/a'` has leaked, the attacker computes `k` from `K` with the CRQC and then derives every non-hardened descendant. So a proof of knowledge of the account-level xprv is forgeable.
- **The master xprv proves nothing if the master xpub leaked.** With `(K_m, c_m)` and the CRQC the attacker gets `(k_m, c_m)` and can derive every key, hardened or not.
- **The seed `S` is safe.** `(k_m, c_m) = HMAC-SHA512("Bitcoin seed", S)` cannot be inverted. The statement must therefore start from `S` (or from the mnemonic).
- **"Never exposed on Celestia" is not "never exposed".** The same mnemonic and coin type 118 give the same key on the Cosmos Hub, Osmosis and other chains. A key that never signed on Celestia may be exposed elsewhere. The design must not rely on public-key secrecy.

### Out of scope

- Classical theft of the seed (malware, phishing). Whoever holds the seed is the owner, as today.
- Theft before the freeze is active. Preventing that is the job of PROTOCO-4049 and of timely migration.
- Validator consensus keys and other non-account keys. Other issues in the post-quantum project cover them.

## Decision

Specify, but do not yet deploy, a version-gated `MsgRecoverFrozenAccount`. Its proof shows, in zero knowledge, knowledge of a BIP-32 seed that derives the frozen account's public key along a stated path, bound to a PQ destination, the chain ID and the frozen account's identity. The proof system must be a transparent, hash-based STARK with no elliptic-curve or pairing step anywhere in the verified artifact.

We recommend the 64-byte seed `S`, not the mnemonic, as the witness (see [Witness: seed or mnemonic](#witness-seed-or-mnemonic)).

## Detailed Design

### Statement

Public inputs:

| Input | Meaning |
|-------|---------|
| `domain` | Fixed domain separator, for example `"celestia/recover-frozen-account/v1"` |
| `chain_id` | Chain ID of the network, for example `celestia` |
| `frozen_address` | 20-byte address of the frozen account |
| `frozen_account_number` | Account number of the frozen account |
| `frozen_sequence` | Sequence of the frozen account when it was frozen |
| `path` | BIP-32 path as a list of `uint32`, at most 8 levels |
| `destination` | Address of the PQ destination account |

The verifier does not take these values from the message as is. It recomputes them from chain state and the message fields, hashes them into one public-input digest, and checks the proof against that digest. A proof made for one destination or chain cannot be reused with another.

Private witness: the seed `S` (64 bytes).

Relation:

```text
(k, c) := HMAC-SHA512("Bitcoin seed", S)
for each index j in path:
    if j >= 2^31: (IL, IR) := HMAC-SHA512(c, 0x00 || ser256(k) || ser32(j))
    else:         (IL, IR) := HMAC-SHA512(c, serP(k*G) || ser32(j))
    require parse256(IL) < n
    k := parse256(IL) + k mod n;  require k != 0
    c := IR
K := serP(k*G)                                    33-byte compressed public key
require RIPEMD160(SHA256(K)) == frozen_address    or K == the stored public key
```

Notes:

- The path is a public input and is not restricted to `m/44'/118'/...`. Soundness comes from the seed, not from the path, so any path is safe. A free path also covers wallets with custom account indexes, change level 1, and other non-standard paths. A bound on its length bounds the prover's work.
- Checking the address hash, not only a stored public key, covers frozen accounts that never sent a transaction and so have no public key in state.
- BIP-32 says to skip an index when `IL >= n` or the key is zero. The circuit rejects these cases instead. They occur with probability below 2^-127, so no real wallet hits them.

### Witness: seed or mnemonic

| | Seed `S` as witness | Mnemonic as witness |
|---|---|---|
| In-circuit work | about 25 SHA-512 compressions plus 3 scalar multiplications | adds about 4,100 SHA-512 compressions for PBKDF2 |
| BIP-39 passphrase | handled: `S` already includes it | passphrase becomes a second witness |
| SLIP-39 (Shamir) and other seed schemes that feed BIP-32 | handled | not handled |
| Security against a CRQC | same: inverting HMAC-SHA512 is infeasible | same |
| User experience | the wallet derives `S` from the mnemonic off circuit | none needed |

Proving from `S` is about two orders of magnitude cheaper and covers more wallets, with no loss of security. The user still types the mnemonic into the prover; the prover computes `S` locally. We recommend the seed as witness. The mnemonic variant stays as a fallback if a reviewer finds a reason to need it.

### Proof system requirements

1. **Post-quantum soundness.** Only hash-based commitments (FRI, STIR, WHIR or similar). No Groth16, PLONK with KZG, or any BN254 or BLS12-381 step. The common zkVM pattern of wrapping a STARK in Groth16 for cheap EVM verification is excluded.
2. **Zero knowledge.** The witness is the seed. A plain STARK reveals trace values at the FRI query positions, which can leak seed bits. The prover must use a hiding commitment and randomized trace padding, and this must be checked for the exact configuration chosen.
3. **Transparent setup.** No trusted setup ceremony.
4. **Security level.** At least 100 bits, preferably 128, against classical attackers under proven (not only conjectured) FRI soundness, with hash outputs large enough to keep a margin against Grover. Proven-soundness parameters give larger proofs; we accept that.
5. **Client-side proving.** The seed must not leave the user's machine. A remote proving service would see the seed. The prover must run on a consumer laptop in minutes, not hours, with bounded memory.
6. **Deterministic Go verification.** Every validator verifies the proof inside the state machine, so the verifier must give bit-identical results on all platforms (INV-1) and must not panic on malformed bytes (INV-5).
7. **Pinned statement.** The verified program (zkVM image ID or AIR) is a constant fixed per app version, not a governance parameter. Changing it changes which proofs are valid, so it is version-gated (INV-7).

### Candidate proof systems

All entries are as of the time of writing and need to be checked again before implementation.

| Candidate | Fit | Concerns |
|-----------|-----|----------|
| RISC Zero (STARK-only "succinct" receipt, no Groth16 wrap) | Write the relation in Rust with the `k256` and `sha2` crates. Mature tooling. Receipts are documented as zero knowledge. | Verifier is Rust; no maintained Go verifier. Succinct receipt about 200 to 250 KB (estimate). No SHA-512 accelerator, so SHA-512 runs in software on RV32. |
| SP1 (compressed STARK proof, no Groth16 or PLONK wrap) | Same developer experience as RISC Zero. Has secp256k1 precompiles. | Our understanding is that SP1 gets zero knowledge from the Groth16/PLONK wrap and that its STARK proofs are not hiding. If that is still true, it fails requirement 2. Verifier is Rust. |
| Plonky3 with a hand-written AIR | Smallest proofs and fastest proving: an AIR for SHA-512 and secp256k1 is only as large as this statement needs. Supports hiding FRI. | Custom AIR is a large, audit-heavy engineering effort. Verifier is Rust. |
| Winterfell | Simple Rust STARK library with a clear AIR API. | Not zero knowledge out of the box, as far as we know. Less active than Plonky3. |
| Write a Go STARK verifier for one of the above | Native, no FFI. | A second implementation of a complex verifier is a soundness risk of its own. |

The verifier can run in the node in one of three ways:

- **Pure Go port.** Simplest to ship and consistent with `CGO_ENABLED=0` builds. Risk: divergence from the reference verifier.
- **Rust compiled to WebAssembly, run with a pure-Go runtime such as wazero.** Keeps the reference code and is deterministic if floating point and host calls are excluded. Adds a runtime dependency and some speed cost.
- **Rust through cgo.** Fastest, but complicates the release build, the multiplexer and cross-compilation.

The recommendation is to decide after a prototype that measures proof size, verify time and prover time for the seed-witness statement on two candidates (RISC Zero succinct and a Plonky3 AIR).

### Proving cost (estimates)

All numbers in this section are rough estimates from first principles. None were measured.

In-circuit operations for the default path `m/44'/118'/0'/0/i`:

| Step | Operations |
|------|------------|
| Master key | 1 HMAC-SHA512 (about 4 SHA-512 compressions) |
| 5 derivation levels | 5 HMAC-SHA512 (about 20 compressions, 1-block messages) |
| Non-hardened levels need the parent public key | 2 secp256k1 scalar multiplications |
| Final public key | 1 scalar multiplication |
| Address | 1 SHA-256 and 1 RIPEMD-160 compression |
| Mnemonic variant only: PBKDF2 | 2,048 iterations x 2 compressions (inner and outer pads precomputed) = about 4,100 compressions |

In a RISC-V zkVM without a SHA-512 accelerator, one SHA-512 compression is 64-bit arithmetic emulated on 32-bit registers. We estimate 10,000 to 20,000 cycles each. One secp256k1 scalar multiplication is about 0.2 to 1 million cycles with an elliptic-curve accelerator and 5 to 20 million cycles without.

| Variant | Estimated zkVM cycles | Estimated prover time, laptop CPU | Estimated prover time, one GPU |
|---------|----------------------|-----------------------------------|--------------------------------|
| Seed witness, EC accelerator | 1 to 4 million | under 1 to a few minutes | seconds |
| Seed witness, no EC accelerator | 15 to 60 million | several minutes to tens of minutes | under a minute |
| Mnemonic witness | add 40 to 80 million | tens of minutes to more than an hour | 1 to a few minutes |

A hand-written AIR should be well below these zkVM numbers. These estimates are the main reason to prefer the seed witness: it makes client-side proving on a laptop plausible.

### Verifier cost and gas (estimates)

- **Proof size.** STARK proofs with 100 to 128 bits of proven security are about 100 KB to 500 KB (estimate). This fits within `appconsts.MaxTxSize` (8 MiB) and the block size, but it is large compared to normal transactions.
- **Verify time.** About 5 to 100 ms on a validator CPU (estimate). This depends strongly on the hash (Poseidon2 over a small field is fast in-circuit but slower natively than SHA-256 or BLAKE3) and on how the verifier runs.
- **Gas.** The ante handler already charges `TxSizeCostPerByte` (10 gas per byte), so a 250 KB proof costs about 2.5 million gas in size gas alone. The message server must also consume a fixed `RecoverVerifyGas`, set from benchmarks on reference validator hardware, *before* it calls the verifier (INV-4). It must also charge for each balance and delegation it moves.
- **Bounds.** `ValidateBasic` rejects proofs above a fixed maximum size and paths longer than 8 levels before any parsing (INV-2, INV-4).
- **Rate limit.** A per-block cap on recovery messages limits the verify time one block can impose.

### Message and on-chain flow

```protobuf
// Proposed, not final. A new message type is a wire change (INV-6).
message MsgRecoverFrozenAccount {
  string signer          = 1; // the PQ destination; signs and pays fees
  string frozen_address  = 2;
  repeated uint32 path   = 3;
  bytes  proof           = 4;
  uint32 proof_version   = 5; // selects the pinned statement for this app version
}
```

```mermaid
sequenceDiagram
    participant U as User (offline machine)
    participant W as Wallet with ML-DSA key
    participant C as Celestia

    U->>U: enter mnemonic, compute seed S
    U->>U: prove(S; chain_id, frozen addr, acct no, seq, path, destination)
    U->>W: proof
    W->>C: MsgRecoverFrozenAccount signed with ML-DSA, fee from destination
    C->>C: ante: size gas, bounds, ML-DSA signature
    C->>C: msg server: frozen? not yet recovered? consume RecoverVerifyGas
    C->>C: verify STARK against recomputed public inputs
    C->>C: move balances, rewards, delegations; mark recovered; set forward record
    C-->>W: events
```

Rules:

1. **Signer and fees.** The destination signs with its ML-DSA (or hybrid) key and pays fees. It can be funded by anyone, for example a small exchange withdrawal. This keeps the normal fee path: a proof is only verified for a transaction that has already paid for its gas, which blocks a free CPU denial-of-service with invalid proofs. A fee-grant from a third party also works.
2. **Preconditions.** The frozen account exists, is frozen under the v14 decorator, and is not already recovered. The destination is not itself frozen.
3. **Verification.** The message server consumes `RecoverVerifyGas`, rebuilds the public-input digest from chain state and the message, and verifies the proof. Any failure returns an error. The verifier never panics (INV-5).
4. **Effects, in one atomic state transition:**
   - Withdraw all pending staking rewards of the frozen account to the destination.
   - Move all bank balances, every denom, to the destination.
   - Move each delegation to the destination without unbonding. The SDK has no native "transfer delegation". This needs a new staking keeper method in the Celestia cosmos-sdk fork that moves shares and updates distribution starting info. See Open Questions.
   - Move unbonding and redelegation entries, or let them finish and sweep later (next item).
   - Revoke authz and fee-grant grants where the frozen account is the granter.
   - Mark the account recovered and store a forward record `frozen_address -> destination`.
5. **Late arrivals.** Funds that reach the frozen address after recovery (finished unbondings, IBC refunds, transfers) can be swept to the recorded destination by `MsgSweepRecoveredAccount`, signed by the destination. It needs no new proof.
6. **Vesting accounts.** Preserve the vesting schedule on the destination, or move only vested coins and keep a sweep path for the rest. See Open Questions.
7. **Delay and circuit breaker.** A bug in the statement or verifier would let anyone drain every frozen account, so all frozen funds depend on one verifier. Mitigations: (a) `MsgRecoverFrozenAccount` can be disabled through `x/circuit`; (b) optionally, recovery takes effect after a delay (for example 7 days) in a pending state, so governance can halt the path if a bug is found. The legitimate owner cannot contest a forged recovery during the delay, because they cannot sign either, so the delay only helps against systemic bugs.
8. **Version gate.** The message, the verifier and the pinned statement activate at an app-version boundary (INV-7). Before that version the message is rejected.

### Replay and front-running

- **Front-running.** An attacker who copies the proof from the mempool into their own transaction gains nothing: the destination is a public input, so the funds still go to the owner's destination. Changing the destination makes the proof invalid.
- **Replay on Celestia.** After the first success the account is marked recovered, so a second use fails. Account number and sequence also bind the proof to one account instance.
- **Cross-chain replay.** Other Cosmos chains with coin type 118 may adopt a similar scheme for the same keys. `chain_id` and `domain` keep a proof for one chain from being valid on another.
- **Mempool timing.** The proof reveals nothing that helps a CRQC attacker. Unlike "reveal the public key and sign", there is no window in which the attacker can steal.

### Accounts not derived from a seed

The seed proof only helps accounts whose key came from a BIP-32 seed.

- **Raw imported keys** (`celestia-appd keys import` of a private key, keys generated without a mnemonic). There is nothing to prove beyond the private key, which a CRQC has. No cryptographic recovery path exists. These owners must migrate before the freeze.
- **secp256r1 (P-256) keys.** These are mostly passkeys or hardware-bound keys with no seed. Same as raw keys.
- **MPC and threshold wallets.** The key is shared between parties, and often no BIP-39 seed exists. Some providers derive keys with BIP-32 from a shared root, but no single party holds the root. Handle case by case: the main ask is that custodians migrate before the freeze. If a custodian cannot, the options are (a) a proof by the custodian over their own derivation scheme, if it has a hash-protected secret that a CRQC cannot recover; or (b) a governance-approved recovery with off-chain evidence, a high threshold and a delay. Option (b) adds a subjective path and is an attack target, so we do not recommend it as a general mechanism.
- **Pre-registration (applies to everyone).** Before the threat is real, an ECDSA account can sign a commitment to a PQ public key. After the freeze, that PQ key could unlock the account. This needs action before the freeze, so it mostly overlaps with migration (and with upstream `MsgChangePubKey`), but it helps owners who must keep their address, for example vesting accounts.

### Ledger and other hardware wallets

The Ledger Cosmos and Celestia apps use the standard path, so the seed proof applies. The device cannot run a STARK prover. So the user must type the 24-word backup into prover software, which goes against the hardware-wallet model. Guidance:

- Prove on an offline machine, for example a bootable image that ships the prover, and wipe it afterwards.
- Treat the mnemonic as exposed after recovery. Do not derive the PQ destination from the same seed (for example through PQHD). Use a fresh seed or a new device for the destination.
- Users of passphrase-protected Ledger seeds must enter the passphrase too. The seed witness handles this transparently.

### Multisig accounts

A legacy amino multisig address hashes the threshold and all member public keys. To recover it:

- The single-key relation above does not fit a member: the address hashes the whole multisig key, and the stored key is not a member key. Members use a variant instead. It adds public inputs `M` (the amino-encoded multisig public key) and `i` (the member index), and replaces the last line with:

  ```text
  require K == M.pubkeys[i]
  ```

  Outside the circuit, the verifier checks that the first 20 bytes of `SHA256(M)` equal `frozen_address` (or `M` equals the stored public key), that every proof uses the same `M`, that the member indexes are distinct, and that their count is at least `M.threshold`.
- The message carries `M` once and a list of `(i, proof)` pairs, up to the threshold. Each member proves locally; a coordinator bundles the proofs.
- All proofs share the same destination, chain ID and frozen-account binding.
- Proof size and verify gas scale with the threshold. Bound the number of proofs per message.
- Because the message always carries `M`, this also works for a multisig that was never used on chain and so has no public key in state.
- Hybrid multisigs with an ML-DSA member (PROTOCO-4020) may not be frozen at all, depending on PROTOCO-4049's rule. If they are, the threshold must still be met, with PQ members signing normally and ECDSA members proving.

## Alternative Approaches

### Do nothing

Frozen funds stay locked, possibly forever, or until a later decision. This is the simplest and safest choice for protocol complexity. It is the default if this ADR is not implemented. It is harsh on dormant holders and makes the freeze harder to pass in governance.

### Unlock accounts whose public key was never exposed

Let an account with no public key in state sign once, revealing its key, and move everything to a PQ address in that same transaction. This is cheap, but it fails the threat model. A CRQC fast enough to act during the mempool window can front-run it. And the key may be exposed on another coin-type-118 chain even if it never signed on Celestia. A ZK variant that proves knowledge of a private key whose public key hashes to the address is cheaper than the seed proof, but it fails for the same reason: a CRQC can compute that private key from any exposed public key. Rejected as the main path.

### Social or governance recovery

Each owner submits a governance proposal with off-chain evidence. This does not scale, is subjective, and makes governance a target for social-engineering theft. Keep it only as a last resort for MPC custodians.

### Wrap the STARK in Groth16 to shrink it

This is the default path in most zkVMs, and `x/zkism` uses it today. A CRQC can forge Groth16 proofs, so the recovery path would be exactly as weak as the keys it replaces. Rejected.

### Committee or oracle verification

A set of trusted parties verifies proofs off chain and signs approvals with PQ keys. This avoids an on-chain STARK verifier but adds a trusted party who can steal every frozen account. Rejected.

### Prove the mnemonic, not the seed

This has no security benefit, costs about 100 times more to prove, and does not cover BIP-39 passphrases or SLIP-39 without extra work. Kept only as a fallback.

## Consequences

### Positive

- Owners who kept their mnemonic can recover after the freeze. This lowers the cost of freezing early and makes a freeze proposal easier to pass.
- The design does not rely on public-key secrecy, so it also works for keys exposed on other chains.
- Publishing the design early lets wallets tell users now: keep your mnemonic, it is your recovery path.

### Negative

- A STARK verifier in the state machine is a large new consensus-critical dependency. A soundness bug lets anyone drain every frozen account.
- Large transactions (estimated 100 to 500 KB) and a new verify cost per message.
- Raw keys, P-256 keys and most MPC wallets get no cryptographic recovery.
- Hardware-wallet users must expose their mnemonic to a computer.
- New staking logic to move delegations without unbonding, in the cosmos-sdk fork.

### Neutral

- Deployment is deferred. The proof system can be chosen when the field is more mature and the freeze date is known.

## Open Questions

1. Proof system: RISC Zero succinct, SP1, Plonky3 AIR, or other? This needs a prototype that measures prover time on a laptop, proof size and Go-side verify time. The zero-knowledge property of each candidate's STARK-only path must be confirmed.
2. Verifier integration: pure-Go port, WebAssembly with wazero, or cgo?
3. Delegations: add a "transfer delegation" keeper method to the cosmos-sdk fork, or force unbonding to the destination (the chain's unbonding period, currently 14 days and 1 hour, without rewards)?
4. Vesting accounts: keep the schedule on the destination, or sweep vested coins over time?
5. Recovery delay: add a pending period (for example 7 days)? How long?
6. Recovery deadline: should the recovery path close after some years, or stay open forever?
7. Grover margin: is the 128-bit entropy of 12-word mnemonics enough against the long-term quantum search threat to the seed itself, or should the guidance tell such owners to recover early?
8. Validator operator accounts: is the operator role moved too, or must validators migrate before the freeze (likely required)?
9. Interaction with PROTOCO-4049: which account kinds does the freeze cover (multisigs with an ECDSA member, hybrids, P-256)? Can the freeze decorator expose the frozen-at sequence that the statement binds to?
10. Should the destination be restricted to ML-DSA or hybrid accounts, or may it be any non-frozen account?
11. Who builds and audits the reference prover and the offline proving image that wallets ship?

## References

- [PROTOCO-4050](https://linear.app/celestia/issue/PROTOCO-4050): this work item
- [PROTOCO-4049](https://linear.app/celestia/issue/PROTOCO-4049): governance freeze of ECDSA addresses (v14)
- [PROTOCO-4020](https://linear.app/celestia/issue/PROTOCO-4020): ML-DSA-65 and hybrid accounts (v13)
- [BIP-32](https://github.com/bitcoin/bips/blob/master/bip-0032.mediawiki): hierarchical deterministic wallets
- [BIP-39](https://github.com/bitcoin/bips/blob/master/bip-0039.mediawiki): mnemonic code for generating deterministic keys
- [BIP-44](https://github.com/bitcoin/bips/blob/master/bip-0044.mediawiki) and [SLIP-44](https://github.com/satoshilabs/slips/blob/master/slip-0044.md): coin type 118 for Cosmos
- [SLIP-39](https://github.com/satoshilabs/slips/blob/master/slip-0039.md): Shamir backup
- [ADR 022](./adr-022-multi-versioned-state-machine.md): multi-versioned state machine
