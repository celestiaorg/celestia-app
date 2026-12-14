# ADR 035: Post-Quantum User Accounts

## Changelog

- 2026-12-04: Initial draft
- 2026-12-04: Correct the wallet advice on omitting public keys, the migration path for staked and vesting tokens, the cutoff limitation for accounts that never signed, and the note on message keys
- 2026-12-07: Resolve open questions: one flag, AI-agent audit before merge, Fibre keys out of scope
- 2026-12-07: Use the threshold rule for multisigs at the cutoff; note that `MsgChangePubKey` recovery needs a cutoff exception
- 2026-12-08: Make the `MsgChangePubKey` backport a precondition for any cutoff
- 2026-12-11: Update after celestiaorg/cosmos-sdk#317 merged: the keys wrap celestia-core, multisig simulation keeps the secp256k1 placeholder, and the gate must ship before the cosmos-sdk pin includes #317

## Status

Proposed

The cosmos-sdk part is merged to the fork's `main` ([celestiaorg/cosmos-sdk#317](https://github.com/celestiaorg/cosmos-sdk/pull/317)), after the `release/v0.53.x-celestia` branch was cut. Nothing in celestia-app is implemented.

## Summary

Celestia user accounts sign with ECDSA today. A large quantum computer could recover an ECDSA private key from its public key and steal the funds. This ADR adds two new account types in app v13: an **ML-DSA-65 account** and a **hybrid account** (a 2-of-2 multisig of an ECDSA key and an ML-DSA-65 key). Both stay disabled until governance turns them on. A later version (v14) can then reject new ECDSA-only accounts after a cutoff height.

## Glossary

- **ML-DSA-65:** the NIST post-quantum signature scheme of [FIPS 204](https://csrc.nist.gov/pubs/fips/204/final), security category 3.
- **ECDSA-only account:** an account whose key is a single secp256k1 or secp256r1 (P-256) key.
- **Hybrid account:** a `LegacyAminoPubKey` multisig with threshold 2 and two members: one secp256k1 key (for example on a Ledger) and one ML-DSA-65 key (for example a hot key). A thief must break both schemes.
- **Exposed public key:** a public key that is in state or in a past transaction. Celestia stores an account's public key on its first signed transaction.
- **PQHD:** post-quantum hierarchical deterministic key derivation, so that a wallet can derive ML-DSA keys from a mnemonic ([cosmos/cosmos-sdk#26872](https://github.com/cosmos/cosmos-sdk/pull/26872)).

## Context

### What the chain accepts today

The ante handler accepts single-key signatures from secp256k1 and secp256r1 (P-256) keys, and `LegacyAminoPubKey` multisigs of secp256k1 keys. It rejects ed25519 user keys. `PubKeySizeDecorator` (`app/ante/pubkey_size.go`) rejects a multisig member that is not secp256k1, ed25519 or a nested multisig, because the multisig amino codec cannot encode other types.

All of these schemes rely on the discrete logarithm problem, which Shor's algorithm solves. An attacker with a large quantum computer can:

1. read the public key of an account from state (every account that has sent a transaction has one), and
2. compute the private key and sign a transfer of all funds.

Accounts that never sent a transaction expose only the 20-byte address hash, so they are safe until they sign. This gives users a way to migrate: move funds to a quantum-safe account before the attack is practical.

### Upstream support

Cosmos SDK v0.55 adds ML-DSA-65 keys (`cosmos.crypto.mldsa65.PubKey` and `PrivKey`) and the `sig_verify_cost_mldsa65` auth param. The fork has the same support, with the same proto type URLs and amino names, so wallets built for upstream also work on Celestia. In the fork:

- the key type comes from celestiaorg/cosmos-sdk#321 (ML-DSA-65 consensus keys) and wraps celestia-core's `crypto/mldsa65` package, which uses `github.com/cloudflare/circl`; celestiaorg/cosmos-sdk#317 adds the account support on top of it;
- ML-DSA-65 keys can be multisig members, so the hybrid account needs no new code;
- x/auth has the new param (default 750 gas) and a migration (x/auth consensus version 5 to 6);
- SDK simulation uses a 3,309-byte placeholder signature for a single ML-DSA-65 key, so gas estimation does not undercount it. A multisig keeps the 64-byte placeholder: the decorator already multiplies a multisig's placeholder, which holds every member's public key, by `TxSigLimit`, and that covers ML-DSA-65 member signatures ([celestiaorg/cosmos-sdk#333](https://github.com/celestiaorg/cosmos-sdk/pull/333)).

Merging that SDK change into celestia-app without more work would enable ML-DSA-65 accounts at once, in the upgrade that ships it. Today the only thing that rejects an ML-DSA-65 user key is the SDK's `DefaultSigVerificationGasConsumer`, which before #317 returns an error for an unknown key type. #317 makes it charge 750 gas instead. So the gate in this ADR must be in celestia-app before, or in the same pull request as, the cosmos-sdk pin that includes #317.

## Decision

1. In app v13, add two account types: **ML-DSA-65 only** and **hybrid 2-of-2 (secp256k1 + ML-DSA-65)**. No other post-quantum scheme.
2. Ship them **disabled**. A governance-controlled param, `ml_dsa_65_enabled` (default `false`), turns them on without a binary release. While it is `false`, the ante handler rejects every transaction that uses an ML-DSA-65 key.
3. Governance must not turn the gate on before PQHD is merged and backported, and before at least one wallet can create ML-DSA-65 keys from a mnemonic.
4. Do not reject ECDSA-only accounts in v13. Rejecting new ECDSA-only accounts after a cutoff height is a separate change for v14 ([PROTOCO-4048](https://linear.app/celestia/issue/PROTOCO-4048)). Any cutoff requires the `MsgChangePubKey` backport first ([cosmos/cosmos-sdk#26865](https://github.com/cosmos/cosmos-sdk/pull/26865)). This ADR records the recommended cutoff policy.
5. Use the upstream address derivation for ML-DSA-65 keys (`SHA256(pubkey)[:20]`) and the upstream gas default (750), so Celestia stays interoperable with upstream wallets.

## Detailed Design

### Key and signature sizes

| Key type | Public key | Signature | Verify gas |
| --- | --- | --- | --- |
| secp256k1 | 33 B | 64 B | 1,000 |
| secp256r1 | 33 B | 64 B | 500 |
| ML-DSA-65 | 1,952 B | 3,309 B | 750 |
| Hybrid (secp256k1 + ML-DSA-65) | about 2,050 B (multisig encoding) | about 3,390 B (two signatures and a bit array) | 1,750 |

ML-DSA-65 verification on the benchmark machine takes about 0.7 times the time of secp256k1 verification (about 112 µs against 159 µs), so 750 gas is in line with the secp256k1 anchor of 1,000. Verification allocates about 33 KB per signature, which is short-lived.

### Effect on transaction size and gas

Celestia charges `appconsts.TxSizeCostPerByte` (10 gas per byte) for the full transaction bytes. The table is per signer, compared with a secp256k1 signer.

| Item | ML-DSA-65 | Hybrid |
| --- | --- | --- |
| Extra signature bytes | +3,245 B | +3,326 B |
| Extra public key bytes in the signer info | +1,919 B | about +2,017 B |
| Extra size gas per transaction | about +51,600 | about +53,400 |
| Extra verify gas | -250 | +750 |
| Extra write gas on the first transaction (public key stored in the account, 30 gas per byte) | about +57,600 | about +60,500 |
| Extra read gas for each account read (3 gas per byte) | about +5,800 | about +6,000 |

A simple `MsgSend` costs roughly 2 to 3 times the gas of a secp256k1 `MsgSend`. Every transaction must carry the full public key in its signer info, even when the account already has the key in state: the fork's tx adapter (`x/auth/tx/adapter.go`) panics with `signerInfo.PublicKey cannot be nil` when it builds the sign bytes, and the ante handler turns that into an error. So the public key size gas in the table is paid on every transaction, not only the first. Letting wallets omit a stored key would need a change to the signing-data adapter and is out of scope.

Limits that matter:

- `appconsts.MaxTxSize` (8 MiB) and the square size are not affected in practice. A transaction with the maximum `TxSigLimit` of 7 ML-DSA-65 signers is about 37 KB.
- `TxSigLimit` (7) counts an ML-DSA-65 key as one signature, the same as any other key. The hybrid account uses 2.
- Gas estimation: celestia-app has its own `ConsumeGasForTxSizeDecorator` (`app/ante/tx_size_gas.go`). In simulate mode it charges for a 64-byte secp256k1 signature, so it undercounts an ML-DSA-65 signer by about 32,000 gas. It must use the ML-DSA-65 placeholder for a single ML-DSA-65 key only, the same as the SDK does (part of [cosmos/cosmos-sdk#26984](https://github.com/cosmos/cosmos-sdk/pull/26984)). A hybrid multisig keeps the 64-byte placeholder and the `TxSigLimit` factor; a larger placeholder would charge it about 11 times the size gas its signatures need, and Celestia does not refund unused gas. The gas estimation service ([ADR 023](./adr-023-gas-used-and-gas-price-estimation.md)) and `pkg/user` then return correct estimates.

### Activation gate

#### State

Add a small module, `x/pqaccount`, with one params object:

```proto
// Params defines the parameters of the x/pqaccount module.
message Params {
  // ml_dsa_65_enabled allows transactions signed by ML-DSA-65 keys, alone or
  // as a multisig member. Default false.
  bool ml_dsa_65_enabled = 1;
}
```

- `MsgUpdateParams` with the x/gov module account as the authority, and a `Params` query.
- The v13 upgrade adds the store and sets `ml_dsa_65_enabled = false`. Genesis for a new chain also defaults to `false`.
- The module is also the home of the v14 cutoff height (`ecdsa_only_cutoff_height`, PROTOCO-4048), so the post-quantum account policy lives in one place.

This is a new proto package, so it needs explicit engineer approval under INV-6.

#### Ante decorator

Add `MlDsaGateDecorator` to `app/ante/ante.go`, directly before `PubKeySizeDecorator` (and so before `SetPubKeyDecorator` stores a key). If `ml_dsa_65_enabled` is `false`, it returns `ErrInvalidPubKey` when any signer has an ML-DSA-65 key:

- the public key in the signer info, or any member of a multisig in it, at any nesting depth; or
- the public key that the signer account already has in state, including multisig members.

The second check matters only if governance turns the gate off again after it was on (for example, to stop the use of a broken ML-DSA implementation). Then ML-DSA-65 accounts are frozen until the gate is on again. Their funds are not lost.

The decorator reads only committed state and the transaction, so it is deterministic (INV-1). It runs in CheckTx, `PrepareProposal`, `ProcessProposal` and `FinalizeBlock`, because the app runs the ante handler on every path. A proposer cannot include a gated transaction: `ProcessProposal` rejects the block (INV-3).

Funds can be sent to the address of an ML-DSA-65 key while the gate is off, because an address is only 20 bytes. Those funds stay locked until the gate is on. Wallets must not show ML-DSA-65 addresses before activation.

#### Other app changes in v13

- `PubKeySizeDecorator`: accept an ML-DSA-65 key only if it is exactly 1,952 bytes, and accept ML-DSA-65 as a multisig member. `mldsa65.PubKey.Address()` panics on a key of the wrong length, the same as the ed25519 key, so this check must stay before `SetPubKeyDecorator` (INV-5).
- `app/ante/tx_size_gas.go`: the simulation fix above. It affects only simulate mode.
- Upgrade handler: run the x/auth migration (sets `sig_verify_cost_mldsa65 = 750`) and add the `x/pqaccount` store.
- Bump the cosmos-sdk dependency to a commit or release that contains celestiaorg/cosmos-sdk#317 (and #333). celestia-app#8917 pins the fork's `main` at a commit before #317; the pin must not move past #317 until the gate decorator is in place.

#### Version gating

All of this activates at the v13 upgrade height. Blocks of app version 12 and lower run in older binaries through the multiplexer ([ADR 022](./adr-022-multi-versioned-state-machine.md)), whose codecs do not know ML-DSA-65, so they reject these transactions as before (INV-7). In the v13 binary the codec can decode ML-DSA-65 keys from the first v13 block, so the gate decorator must be in the same release as the SDK bump.

#### Turning the gate on

A governance proposal with `MsgUpdateParams{ml_dsa_65_enabled: true}`. Preconditions:

1. PQHD is merged upstream and backported to the fork.
2. At least one wallet can create, back up and restore ML-DSA-65 keys and hybrid accounts.
3. The ML-DSA-65 implementation (circl, the SDK key type and the ante changes), both in our forks and upstream, has been audited by AI agents. The audit happens before the implementation PRs merge, and a PR does not merge until the team is confident in its code.

One flag covers both ML-DSA-65-only accounts and hybrid accounts. Governance cannot turn on hybrid accounts separately.

### Wallet dependency: PQHD

BIP-32 derivation works only for elliptic-curve keys. Without PQHD a wallet cannot restore an ML-DSA-65 key from a mnemonic, and a user who loses the device loses the funds. PQHD ([cosmos/cosmos-sdk#26872](https://github.com/cosmos/cosmos-sdk/pull/26872)) must land and be backported before any wallet ships ML-DSA-65 accounts. The fork's keyring and `keys add` do not support ML-DSA-65 yet for this reason.

### Migration path for users

There is no in-place rekey today. A user creates a new ML-DSA-65 or hybrid account and sends the spendable funds to it. Other assets do not move with a transfer:

- **Staked tokens.** `MsgBeginRedelegate` keeps the same `DelegatorAddress` and only changes the validator, so it cannot move stake to a new account. The user must undelegate, wait for the unbonding period (`appconsts.UnbondingTime`, 14 days and 1 hour), send the released tokens to the new address, and delegate again from it.
- **Locked vesting tokens.** A vesting account can send only its vested (spendable) balance. Tokens that are still locked stay at the old address until they vest, so the user must keep the old key until the end of the schedule and move each portion as it unlocks. The vesting schedule cannot be recreated at the new address.
- **Authz and feegrant grants.** The user must create them again from the new address.

The old account stays exposed to a quantum attacker for as long as it holds unbonding or locked vesting tokens.

Upstream `MsgChangePubKey` ([cosmos/cosmos-sdk#26865](https://github.com/cosmos/cosmos-sdk/pull/26865)) would let an account replace its key in place and keep its address, delegations and grants. Celestia should backport it once it is merged upstream. It is out of scope for v13.

### Cutoff height for ECDSA-only accounts (v14, PROTOCO-4048)

**Precondition:** do not activate any cutoff until `MsgChangePubKey` ([cosmos/cosmos-sdk#26865](https://github.com/cosmos/cosmos-sdk/pull/26865)) is merged upstream and backported to Celestia, with the cutoff exception in option 3 below. Without it, anyone can send tokens to an ECDSA-derived address after the cutoff. x/bank `SendCoins` then creates the account with `NewAccountWithAddress`, which gives it an account number at or above the cutoff. The owner's first transaction is rejected, and because the address is derived from the ECDSA key, no new key can unlock it. `MsgChangePubKey` lets that owner rotate to a post-quantum key in place, keeping the address and the funds.

From the cutoff, the chain rejects a signer whose account has no public key in state when the key in the signer info has only classical members (secp256k1, secp256r1 or ed25519). Accounts that already have a key keep working. A multisig counts as classical when its classical members alone can meet its threshold, counted recursively through nested multisigs. So a 2-of-2 hybrid account is allowed, but a 1-of-2 multisig of a secp256k1 key and an ML-DSA-65 key is rejected, because the classical key alone can authorize every transaction. #8883 currently allows any multisig with at least one post-quantum member and must be changed to this threshold rule, which is the rule the governance freeze in [celestia-app#8884](https://github.com/celestiaorg/celestia-app/pull/8884) already uses.

The implementation in [celestia-app#8883](https://github.com/celestiaorg/celestia-app/pull/8883) (`ClassicalAccountCreationDecorator`) activates at app version 14, not at a governance-set height, and it checks only whether the account has a public key in state. This has a limitation: **it also catches existing addresses that received tokens but never signed a transaction**, including vesting accounts from genesis that never signed. Those accounts have no public key in state, so their first transaction after the cutoff is rejected. Their address is derived from the ECDSA key, so a new key cannot unlock them, and without `MsgChangePubKey` the funds stay locked.

Ways to avoid locking these funds, in order of preference:

1. **Grandfather existing accounts.** The v14 upgrade records the next account number. The rule applies only to accounts with an account number at or above it, that is accounts created after the cutoff. Existing addresses expose only a 20-byte hash until they sign, so letting them register a classical key once is no worse than today.
2. **Announce in advance.** Ask holders of receive-only addresses (exchanges, custodians, genesis and vesting accounts) to send one transaction, such as a self-send, before the cutoff. This registers the key, after which the account keeps working. It cannot reach every holder, so it is not enough alone.
3. **`MsgChangePubKey`** (required, see the precondition above). Once backported, it lets such an account register a post-quantum key in place. Upstream requires the current key to authorize the change, so the transaction still carries a classical signer key and the cutoff rejects it before the message runs. This option therefore also needs an explicit cutoff exception: a transaction whose only message is a valid `MsgChangePubKey` to a post-quantum key is allowed.

Recommended policy: set the cutoff only after `MsgChangePubKey` is backported and a wallet ships ML-DSA-65 accounts, and announce it well in advance (at least one full upgrade cycle), so that exchanges, custodians and wallets can switch account creation. This ADR recommends a governance param in `x/pqaccount` for the cutoff height, because the date depends on wallet readiness that the protocol team does not control. #8883 uses the v14 app version instead; the two should be reconciled before v14.

## Alternative Approaches

- **Enable ML-DSA-65 at the v13 upgrade, with no gate.** Rejected. No wallet can use it safely before PQHD, and a gate lets the network enable it without a coordinated binary release once wallets and the review are ready.
- **Gate by app version only (enable in v14).** Rejected. It ties activation to the upgrade schedule. A governance param can be flipped as soon as the preconditions hold.
- **Use the x/auth param as the gate (for example, `sig_verify_cost_mldsa65 = MaxUint64` means "off").** Rejected. It gives a confusing out-of-gas error, breaks gas estimation, and puts a policy switch in a pricing param.
- **A new composite hybrid key type instead of a 2-of-2 multisig.** Rejected. It needs new code in the SDK, wallets and Ledger apps. The multisig works today with an existing Ledger secp256k1 key and needs no new consensus code.
- **ML-DSA-44.** Smaller (2,420 B signature, 1,312 B public key) but security category 2. Upstream chose ML-DSA-65; using the same scheme keeps wallet interoperability.
- **FN-DSA (Falcon).** Much smaller signatures (about 666 B) but FIPS 206 is not final, and signing needs constant-time floating point, which is hard to implement safely in wallets.
- **SLH-DSA (SPHINCS+).** Conservative hash-based security, but signatures are 7.8 KB to 17 KB and verification is slower.
- **ADR-028 address derivation for ML-DSA-65.** Rejected for interoperability: upstream uses `SHA256(pubkey)[:20]`. A 160-bit address still needs a second preimage to attack a given account, which costs about 2^80 quantum operations with Grover's algorithm.

## Consequences

### Positive

- Users get a quantum-safe account type, and a hybrid type that stays safe if either scheme breaks.
- The activation date is a governance decision, not tied to a binary release.
- Wallets built for upstream Cosmos SDK v0.55 interoperate with Celestia.

### Negative

- ML-DSA-65 transactions are about 5 KB larger per signer and cost 2 to 3 times the gas of a secp256k1 transaction. An ML-DSA-65 account stores about 1.9 KB more in state.
- A new module and proto package to maintain.
- Users must move funds to a new address until `MsgChangePubKey` exists. Staked tokens need a full unbonding period first, locked vesting tokens can move only as they vest, and grants must be created again.

### Neutral

- No change for existing accounts. ECDSA stays accepted in v13.
- The SDK change is consensus-breaking. It is on the fork's `main`, which became a new release line when `release/v0.53.x-celestia` was cut.

## Open Questions

- None at this time.

Out of scope: keys inside Fibre messages, such as `PaymentPromise.SignerPublicKey` (x/fibre). Today its fixed `secp256k1.PubKey` type and 33-byte length check exclude ML-DSA-65 keys. Post-quantum Fibre keys are handled separately from this ADR.

## References

- [FIPS 204: Module-Lattice-Based Digital Signature Standard](https://csrc.nist.gov/pubs/fips/204/final)
- [celestiaorg/cosmos-sdk#317](https://github.com/celestiaorg/cosmos-sdk/pull/317): ML-DSA-65 account support (merged)
- [celestiaorg/cosmos-sdk#321](https://github.com/celestiaorg/cosmos-sdk/pull/321): ML-DSA-65 key type (merged)
- [celestiaorg/cosmos-sdk#333](https://github.com/celestiaorg/cosmos-sdk/pull/333): multisig simulation placeholder
- [cosmos/cosmos-sdk#26872](https://github.com/cosmos/cosmos-sdk/pull/26872): PQHD
- [cosmos/cosmos-sdk#26865](https://github.com/cosmos/cosmos-sdk/pull/26865): `MsgChangePubKey`
- [cosmos/cosmos-sdk#26984](https://github.com/cosmos/cosmos-sdk/pull/26984): gas estimation for large signatures
- [PROTOCO-4020](https://linear.app/celestia/issue/PROTOCO-4020), [PROTOCO-4048](https://linear.app/celestia/issue/PROTOCO-4048)
