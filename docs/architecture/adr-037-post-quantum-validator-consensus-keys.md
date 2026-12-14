# ADR 037: Post-Quantum Validator Consensus Keys

## Changelog

- 2026-12-07: Initial draft
- 2026-12-10: ML-DSA-65 is enabled by a governance proposal after the upgrade, not by the upgrade handler

## Status

Proposed

The celestia-core part is two open pull requests ([celestiaorg/celestia-core#3891](https://github.com/celestiaorg/celestia-core/pull/3891), [#3892](https://github.com/celestiaorg/celestia-core/pull/3892)). The cosmos-sdk part is a stack of four open draft pull requests ([celestiaorg/cosmos-sdk#320](https://github.com/celestiaorg/cosmos-sdk/pull/320) to [#323](https://github.com/celestiaorg/cosmos-sdk/pull/323)). Nothing in celestia-app is implemented.

## Summary

Celestia validators sign blocks with Ed25519 today. A large quantum computer could recover a validator's private key from its public key and forge its votes. This ADR adds **ML-DSA-65 as a validator consensus key type**, and a **key rotation transaction** that lets a validator move from its Ed25519 key to an ML-DSA-65 key without leaving the active set, re-delegating or losing its signing history. Ed25519 stays valid. Each validator signs with one algorithm; there is no hybrid consensus signature.

[ADR 035](https://github.com/celestiaorg/celestia-app/pull/8885) covers post-quantum user accounts. This ADR covers only the key a validator uses to sign blocks.

## Glossary

- **ML-DSA-65:** the NIST post-quantum signature scheme of [FIPS 204](https://csrc.nist.gov/pubs/fips/204/final), security category 3.
- **Consensus key:** the key a validator uses to sign proposals, votes and compact blocks, separate from the operator's account key. Slashing, evidence and several app modules identify a validator by the 20-byte **consensus address** derived from it.
- **H:** the height of the block that executes a rotation transaction.
- **Apply height:** H+2, the first block the new key signs and the block in which the SDK swaps its own records.
- **Old key:** a key a validator has rotated away from. It stays reserved while evidence against it can still be submitted.
- **Historical info:** the validator set snapshot that x/staking stores at every height. The snapshot at height `h` describes the set that signs `h+1`.

## Context

### What the chain accepts today

The consensus parameter `validator.pub_key_types` is `[ed25519]`. A validator chooses its consensus key in `MsgCreateValidator` and can never change it. The only way to use a different key is to create a new validator and ask every delegator to redelegate, which costs the validator its position, signing history and commission settings.

Ed25519 relies on the discrete logarithm problem, which Shor's algorithm solves. Every consensus public key is in state and in the validator set that any node serves for every height, so all of them are exposed. An attacker who recovers the keys of more than one third of the voting power can sign conflicting votes and break the chain's safety guarantee, and with more than two thirds can finalize any block alone. Unlike a user account, a validator cannot hide its key by not transacting.

### Upstream support

CometBFT added an ML-DSA-65 key type and raised its signature size limits, and Cosmos SDK added `MsgRotateConsPubKey` with the state machine around it. Both needed several follow-up fixes after the first release, so the backports use the upstream `main` revisions, not a tagged version:

- **celestia-core** ports the key package, protobuf field `mldsa65 = 4` in the consensus public key, the larger signature and commit size limits, and the remote signer changes.
- **cosmos-sdk** ports the SDK key wrapper, `MsgRotateConsPubKey`, the deferred key swap, slashing and evidence handling for old keys, a rotation fee, and genesis export and import. It adapts them to the fork's staking store layout, lazy migrations and separate `x/evidence` module.

Merging these does not enable anything. ML-DSA-65 is not in the allowlist, so `MsgCreateValidator` and `MsgRotateConsPubKey` reject an ML-DSA-65 key until governance adds it.

### Relationship to ADR 035

Both ADRs use the SDK type `cosmos.crypto.mldsa65.PubKey`. The gate in ADR 035 (`ml_dsa_65_enabled`) checks the keys that sign a transaction. A consensus key is carried inside the body of `MsgCreateValidator` or `MsgRotateConsPubKey`, and the operator's account key signs the transaction. So that gate does not cover consensus keys, and a validator can rotate to ML-DSA-65 while still using a secp256k1 operator account.

## Decision

1. Add **ML-DSA-65** as a validator consensus key type: one algorithm per validator, no hybrid signature, no other post-quantum scheme.
2. Add **`MsgRotateConsPubKey`**, which takes effect two blocks after it executes.
3. Ship it **disabled** and enable it by **governance**. The upgrade leaves `validator.pub_key_types` at `[ed25519]`. A governance proposal adds `ml_dsa_65` once the preconditions in [Turning ML-DSA-65 on](#turning-ml-dsa-65-on) hold. Until then, `MsgRotateConsPubKey` can only rotate to another Ed25519 key.
4. Keep Ed25519 valid, with no deadline to rotate.
5. Charge a burned **rotation fee of 1,000,000 utia (1 TIA)** and allow **one rotation per validator per unbonding period**.
6. Keep an old key slashable for the evidence window in force at its rotation, and do not change the unbonding time or the evidence age in the upgrade that enables rotation.
7. Do **not** require an on-chain proof that the operator holds the new private key. This keeps the upstream message shape.
8. Record the pending new key in staking historical info.

## Detailed Design

### Key and signature sizes

| Key type | Public key | Signature |
| --- | --- | --- |
| Ed25519 | 32 B | 64 B |
| ML-DSA-65 | 1,952 B | 3,309 B |

With 100 validators (the mainnet `max_validators`), the signatures in one commit grow from 6.4 KB to about 331 KB, and one validator set's public keys from 3.2 KB to about 195 KB. These are planning figures; the measured sizes and their effect on block time are an activation gate (see [Open Questions](#open-questions)).

celestia-core raises one global maximum signature size instead of a limit per key type. Each key type's verifier still enforces its exact length. The consequence is that the space reserved for the commit in every block grows by about 325 KB at 100 validators from the first block after the upgrade, even while every validator is still on Ed25519.

A validator set that mixes key types cannot use the Ed25519 batch verifier, so commits are verified one signature at a time during the transition and after it.

### Rotation timeline

Validator set updates returned by the application at height `H` take effect in the consensus engine at height `H+2`. The SDK validator record must therefore stay consistent with the delayed activation of the new consensus key.

| Block height | Active consensus signing key (celestia-core) | Validator consensus key (SDK state) |
| --- | --- | --- |
| `H` (rotation tx executes) | Old | Old |
| `H+1` | Old | Old |
| `H+2` (rotation activates) | New | Old → New during `EndBlock` |
| `H+3` | New | New |

The two-block delay ensures that the consensus engine knows about a validator set change before it takes effect. At `H+2` the validator signs with its new key, while the SDK keeps the old key until `EndBlock`, because `BeginBlock` of `H+2` still processes the commit for `H+1`, which the old key signed.

At height H the staking `EndBlock` returns the old key with power 0 and the new key with the validator's power. A power or status change at H or H+1 is merged into those updates, so the engine never receives two entries for one validator.

### State and limits

All new state is in the existing x/staking store. No new store is mounted.

- **One rotation per unbonding period.** A validator that has rotated cannot rotate again until `UnbondingTime` (14 days and 1 hour) has passed. This bounds how many old keys the chain must track per validator.
- **Reserved addresses.** No validator can be created with, or rotate to, a key that is another validator's current key, pending new key, or old key still inside its evidence window.
- **Fee.** `key_rotation_fee` is a new x/staking param. The operator pays it to the `key_rotation_fee_pool` module account, which burns it in the same transaction. The staking pools are not touched. The staking migration (consensus version 5 to 6) sets it to 1,000,000 of the bond denom.

The fee and the rate limit together bound the validator set churn and the extra state that rotations can cause (INV-4).

### Slashing and evidence

When the swap happens at the end of H+2, a new staking hook, `AfterValidatorConsKeyUpdated`, moves the validator's signing info, missed-block bitmap and tombstone flag from the old consensus address to the new one. A rotation cannot reset a downtime counter or clear a tombstone.

If double-sign evidence names an old key, x/evidence looks up the validator that rotated away from it and slashes, jails and tombstones that validator under its current address, using the height and power of the infraction.

An old key stays reserved until both of these have passed:

- **Time:** the block time at H plus the larger of `UnbondingTime` and the evidence `MaxAgeDuration`. Both are 14 days and 1 hour on Celestia.
- **Height:** the apply height plus the evidence `MaxAgeNumBlocks` (1,011,000). At 0.8 second blocks that is about 225 hours, so the time condition is the later one unless blocks average more than 1.2 seconds.

Both values are fixed when the rotation is submitted, as they are upstream. If the unbonding time or the evidence age is raised later, the keys already rotated away from keep their original, shorter window, and evidence that arrives after it is not attributed to anyone. `app/param_filters.go` already stops governance from changing the unbonding time and the evidence params, so only an app version change can alter them. **Rule: an upgrade must not raise these values while any old key is still reserved, and the upgrade that enables rotation must not change them at all.**

### Historical info

x/staking stores a validator set snapshot in `BeginBlock` of every height `h`, and that snapshot describes the set that signs `h+1`. Between H and H+2 the SDK record still holds the old key, so without a change the snapshots taken at H+1 and H+2 would name the old key for blocks that the new key signs.

| Snapshot taken at | Describes signers of | Key in the SDK record | Key written to the snapshot |
| --- | --- | --- | --- |
| H | H+1 | Old | Old |
| H+1 | H+2 | Old | New |
| H+2 | H+3 | Old (the swap is later, in `EndBlock`) | New |
| H+3 | H+4 | New | New |

The SDK fork writes the pending new key into those two snapshots. Upstream does not; this is a fork-only change. x/fibre verifies a certificate at `promiseHeight` against the snapshot at `promiseHeight - 1`, so it depends on this.

### Effect on other app modules

- **x/fibre.** Certificate validation converts the whole historical validator set to Ed25519 keys and rejects it if any key is not 32 bytes (`x/fibre/keeper/validator_set_cache.go`). It accepts validator signatures of exactly 64 bytes and verifies them with the Ed25519 batch verifier (`x/fibre/types/msgs.go`, `x/fibre/keeper/preverify.go`). So once any bonded validator has an ML-DSA-65 key, whether it was created with one or rotated to one, every Fibre certificate checked against that set fails, not only that validator's signature. [PROTOCO-4036](https://linear.app/celestia/issue/PROTOCO-4036) must fix all three files. That work is out of scope here, but it must ship before the proposal that enables ML-DSA-65 (see [Turning ML-DSA-65 on](#turning-ml-dsa-65-on)), because the first such validator can join the set two blocks after the proposal passes. The fix changes consensus, so it ships in the v13 upgrade or a later one.
- **x/valaddr.** Fibre provider records are keyed by consensus address, and the module has no staking hooks. Its `EndBlocker` sweep (`RemoveStaleFibreProviders`) deletes a record when no validator has that consensus address, which becomes true for the old address as soon as a rotation applies. Without a change a rotating validator loses its provider record. x/valaddr must implement `AfterValidatorConsKeyUpdated`, registered with the staking keeper next to distribution and slashing, and move the record to the new address. This also ships in the same upgrade.

### Effect on IBC

A counterparty chain tracks Celestia with a Tendermint light client. Every client update carries a Celestia commit, the validator set that signed it and the validator set the client already trusts, and the counterparty decodes and verifies all three with its own software.

- **One ML-DSA-65 validator is enough.** Every bonded validator is in the validator set, so once a single validator with an ML-DSA-65 key is active, every update contains that key. A counterparty whose CometBFT does not know the key type rejects the update: the transaction decoder refuses the unknown field, and the light client fails to convert the validator set. This does not depend on that validator's voting power.
- **What a counterparty needs.** A CometBFT release with ML-DSA-65 keys. Upstream added the key type in v0.38.26 and v0.40.0 at the same protobuf field number, and celestia-core uses the same key implementation. Earlier v0.38 releases, the v0.39 line and v1.0 do not have it. The counterparty does not need to allow ML-DSA-65 in its own validator set.
- **What happens otherwise.** Updates fail, the client is not frozen, and packets stop being relayed. If no update succeeds within the client's trusting period the client expires, and recovering it needs a governance proposal on the counterparty.
- **Size.** With 100 ML-DSA-65 validators an update is about 720 KB (one commit and two validator sets), up from about 13 KB. It must fit the counterparty's transaction size and gas limits.

Clients that Celestia hosts for other chains are not affected.

### App changes

- **Dependencies.** Bump celestia-core, cosmos-sdk, `cosmossdk.io/api` and `cosmossdk.io/x/evidence` to releases that contain the changes above. They must move together: x/evidence is a separate module with its own `replace` line in `go.mod`, and the two fail differently if they do not. A new x/evidence with an old cosmos-sdk does not compile. An old x/evidence with a new cosmos-sdk compiles but ignores evidence against old keys.
- **Module account.** Register `key_rotation_fee_pool` with the `Burner` permission in `maccPerms`. The staking keeper checks for it when the app is constructed, so a missing account stops the node at startup instead of at the first rotation.
- **Upgrade handler.** `RunMigrations` already runs in the upgrade handler and will run the x/staking 5 to 6 migration. The handler does not change `validator.pub_key_types`.
- **Default consensus params.** `DefaultConsensusParams` (`app/default_overrides.go`) keeps celestia-core's default, `[ed25519]`. A new chain that wants ML-DSA-65 from its first block (a devnet, for example) sets it in its genesis.
- **Param filters.** `consensusParamFilter` today only accepts celestia-core's default, `[ed25519]`, so it would reject the proposal that enables ML-DSA-65. From v13 it accepts `[ed25519, ml_dsa_65]`, and `[ed25519]` only while ML-DSA-65 has not been added. Before v13 it accepts only `[ed25519]`. It rejects any other list, including one without Ed25519. `stakingParamFilter` checks only the bond denom and the unbonding time, so governance can change `key_rotation_fee`.
- **Version gate.** `MsgRotateConsPubKey` is rejected before v13, also inside `MsgExec` and governance proposals.

### Turning ML-DSA-65 on

A governance proposal with x/consensus `MsgUpdateParams` that sets `validator.pub_key_types` to `[ed25519, ml_dsa_65]`. The message replaces the block, evidence and validator params together, so the proposal restates the current block and evidence params. The param filters check the evidence and validator params, but do not require the block params to stay unchanged. Preconditions:

1. The signers, light clients, Hermes versions and IBC counterparties in [Open Questions](#open-questions) are confirmed compatible. A counterparty needs to verify ML-DSA-65, not to allow it in its own validator set.
2. Fibre accepts validators with ML-DSA-65 keys ([PROTOCO-4036](https://linear.app/celestia/issue/PROTOCO-4036)). Until then one such validator stops every Fibre certificate.
3. The capacity limits in [Open Questions](#open-questions) are agreed and the release benchmark meets them.
4. Operators have a supported way to generate an ML-DSA-65 consensus key.

Enabling is one-way: the param filter rejects a proposal that removes `ml_dsa_65` again. celestia-core checks every validator update with non-zero power against the allowlist, and x/staking sends one, carrying the validator's key, whenever its power changes. Without ML-DSA-65 in the allowlist, the next delegation to, unbonding from or slash of a validator that already signs with an ML-DSA-65 key would fail that check and halt the chain. Stopping the use of a broken ML-DSA-65 implementation therefore needs a binary release, not a parameter change.

### Invariants

- **INV-5 (no panics on untrusted input).** `mldsa65.PubKey.Address()` panics on a key of the wrong length, and unpacking an `Any` does not check the length. The SDK validates the key before deriving an address in `MsgCreateValidator`, `MsgRotateConsPubKey` and genesis validation.
- **INV-6 (wire changes).** New protobuf surface: consensus public key field `mldsa65 = 4`, the package `cosmos.crypto.mldsa65`, `MsgRotateConsPubKey`, x/staking `Params.key_rotation_fee`, and two x/staking genesis fields for rotation history and pending rotations.
- **INV-7 (version gating).** Blocks from before the upgrade run in older binaries through the multiplexer ([ADR 022](./adr-022-multi-versioned-state-machine.md)), which know neither the key type nor the message. An old binary cannot follow a validator set that contains an ML-DSA-65 key, so after the first rotation a rollback is a coordinated recovery, not a restart of the old binary.

### What a validator does

The on-chain rotation does not change the key a node signs with. `FilePV` loads its key once at start, and the remote signer protocol's public key request carries no height, so a running node does not switch by itself. The recommended procedure uses a second node and needs no switch:

1. Start a standby full node that holds the new key and let it sync. Its key is not in the validator set, so it only observes.
2. Check that the standby holds the key that will be submitted. There is no on-chain proof of possession.
3. Submit `MsgRotateConsPubKey` from the operator account.
4. At H+2 the validator set names the new key. The standby starts signing, and the original node is no longer asked to sign.
5. Stop the original node.

The validator misses no blocks. The two nodes hold different keys and only one of those keys is in the validator set at any height, so they cannot double-sign each other. The double-sign protection state of each node is left alone.

A single node can also be stopped, given the new `priv_validator_key.json` and restarted, but it misses blocks around H+2 and the timing must be exact.

## Alternative Approaches

- **Enable ML-DSA-65 in the upgrade handler.** Rejected. It ties activation to the upgrade, so everything in [Turning ML-DSA-65 on](#turning-ml-dsa-65-on) would have to be ready by the upgrade height, with no later checkpoint. A proposal can pass as soon as the preconditions hold, without a binary release.
- **Create a new validator and redelegate.** Works today with no protocol change, once the key type is allowed. Rejected as the migration path: every delegator must act, and the validator loses its history and its place in the set.
- **Hybrid consensus signatures (Ed25519 and ML-DSA-65 on every vote).** Rejected. It needs a new signature format in celestia-core and every light client, and makes every commit larger than ML-DSA-65 alone. Upstream chose single-algorithm keys, and staying compatible with upstream keeps Hermes, light clients and signers interoperable.
- **Require a proof of possession in `MsgRotateConsPubKey`.** Rejected for now. It changes the upstream message, and the failure it prevents harms only the validator that made the mistake: it stops signing and cannot rotate again for an unbonding period.
- **ML-DSA-44, FN-DSA (Falcon), SLH-DSA.** See ADR 035. The same reasons apply, and upstream supports only ML-DSA-65 for consensus keys.

## Consequences

### Positive

- Validators can move to a quantum-safe consensus key without losing delegations, history or their place in the set.
- Rotation is useful beyond post-quantum migration: a validator can replace a consensus key it suspects is compromised.
- Equivocation by a key that was rotated away is still slashed.

### Negative

- Commits and validator sets are about 50 to 60 times larger for ML-DSA-65 validators. The block header itself does not grow, because it holds only hashes of the validator set and the commit. What grows is everything that carries the commit or the validator set: blocks (each includes the previous block's commit), light client updates, IBC client updates and block storage.
- Less block space for transactions from the first block after the upgrade, because the commit reserve is sized for ML-DSA-65.
- Mixed validator sets lose Ed25519 batch verification.
- IBC client updates fail on any counterparty that cannot verify ML-DSA-65 as soon as one validator rotates (see [Effect on IBC](#effect-on-ibc)).
- Rotating without missing blocks needs a second node for the handover.
- The unbonding time and the evidence age cannot be raised freely once validators have rotated.

### Neutral

- Ed25519 validators are unaffected until they choose to rotate.
- When validators can use ML-DSA-65 is a governance decision, not tied to a binary release.
- The SDK and celestia-core changes are consensus-breaking and need new release lines.

## Open Questions

- **Remote signers.** The standby procedure above is the one upstream tests, with Ed25519 keys and the file signer. It has not been run with an ML-DSA-65 standby, with a remote signer or KMS, or on a Celestia network. What do operators of remote signers do?
- **Capacity.** What block time, propagation latency, storage growth and RPC response sizes are acceptable with 100 ML-DSA-65 validators? Agree the limits before running the release benchmark.
- **Ecosystem readiness.** Which signers, light clients (including celestia-node and Rust clients), Hermes versions and IBC counterparties must be confirmed compatible before the first rotation? A counterparty needs to verify ML-DSA-65, not to allow it in its own validator set. These must be confirmed before the proposal that enables ML-DSA-65.
- **Rollout.** In what order do validators rotate? A light client needs enough voting power in common between the header it trusts and the one it verifies, so many rotations close together can break skipping verification even for clients that support ML-DSA-65.

Out of scope: user account keys (ADR 035), validator signatures and signer keys inside Fibre messages ([PROTOCO-4036](https://linear.app/celestia/issue/PROTOCO-4036)), P2P node identity keys, and removing Ed25519 from the allowlist.

## References

- [FIPS 204: Module-Lattice-Based Digital Signature Standard](https://csrc.nist.gov/pubs/fips/204/final)
- [celestiaorg/celestia-core#3891](https://github.com/celestiaorg/celestia-core/pull/3891), [#3892](https://github.com/celestiaorg/celestia-core/pull/3892): ML-DSA-65 keys, commit sizing and remote signer limits
- [celestiaorg/cosmos-sdk#320](https://github.com/celestiaorg/cosmos-sdk/pull/320), [#321](https://github.com/celestiaorg/cosmos-sdk/pull/321), [#322](https://github.com/celestiaorg/cosmos-sdk/pull/322), [#323](https://github.com/celestiaorg/cosmos-sdk/pull/323): core dependency, ML-DSA-65 consensus keys, key rotation, genesis and historical info
- [cosmos/cosmos-sdk#26436](https://github.com/cosmos/cosmos-sdk/pull/26436), [#26440](https://github.com/cosmos/cosmos-sdk/pull/26440), [#26455](https://github.com/cosmos/cosmos-sdk/pull/26455), [#26460](https://github.com/cosmos/cosmos-sdk/pull/26460), [#26481](https://github.com/cosmos/cosmos-sdk/pull/26481), [#26616](https://github.com/cosmos/cosmos-sdk/pull/26616), [#26641](https://github.com/cosmos/cosmos-sdk/pull/26641): the upstream rotation work
- [ADR 035: Post-Quantum User Accounts](https://github.com/celestiaorg/celestia-app/pull/8885)
- [PROTOCO-4022](https://linear.app/celestia/issue/PROTOCO-4022), [PROTOCO-4023](https://linear.app/celestia/issue/PROTOCO-4023), [PROTOCO-4036](https://linear.app/celestia/issue/PROTOCO-4036)
