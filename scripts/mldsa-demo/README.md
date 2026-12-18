# ML-DSA-65 devnet demo (Loom runbook)

A single-validator celestia-app v13 devnet. We turn on ML-DSA-65 for user
accounts and validators with one governance proposal, rotate the validator to
an ML-DSA-65 consensus key with no missed blocks, and send funds from an
ML-DSA-65 account.

Runtime: about 4 minutes of commands (last run end to end on 18 December 2026). Plan about 8 minutes with narration.

## Before you record

Check out this branch (main at 59dd66b plus these scripts) and build
`celestia-appd`. Everything the demo needs is on main
(PRs #8978, #8979, #8980, #8981 and #8983).

```bash
cd ~/celestia-app && git fetch origin claude/awesome-mayer-vdu2f2 && git checkout claude/awesome-mayer-vdu2f2
```

```bash
make build-standalone
```

The scripts use `build/celestia-appd` from this checkout and keep node data
in `~/mldsa-demo`. Set `BIN` or `DEMO` to override either.

```bash
cd scripts/mldsa-demo
```

Needs `jq` and `curl`. The scripts use ports 26656/26657/9090 (validator) and
36656/36657/39090 (standby). Do one dry run first: `./01-start-devnet.sh`
through `./05-mldsa-send.sh`, then `./99-stop.sh --clean`.

Tip: use a large terminal font. Each script prints the commands it runs.

## Script and talking points

### 0. Intro (30 s)

- v13 adds ML-DSA-65 (FIPS 204) for user accounts (ADR-035) and validator
  consensus keys (ADR-037).
- Both ship **off**. Governance turns them on, without a binary release.
- This devnet runs `celestia-appd` built from main.

### 1. `./01-start-devnet.sh` (40 s)

- One validator with a normal Ed25519 consensus key and a secp256k1 operator
  account.
- A second node, the **standby**, made with
  `celestia-appd init --consensus-key-type ml_dsa_65`. Its key is 1,952 bytes;
  Ed25519 is 32. It syncs, but it does not sign: its key is not in the
  validator set yet.

### 2. `./02-before-governance.sh` (60 s)

- `keys add pq --key-type ml_dsa_65` makes an ML-DSA-65 account from a 24-word
  mnemonic. Derivation follows the draft PQHD scheme (cosmos/cosmos-sdk#26872),
  so upstream wallets derive the same key.
- Anyone can send funds **to** an ML-DSA-65 address: an address is only 20
  bytes.
- Spending **from** it fails: `ML-DSA-65 keys are disabled` (the x/pqaccount
  ante gate).
- Rotating the validator to the ML-DSA-65 key fails:
  `got: ml_dsa_65, expected: [ed25519]`.

### 3. `./03-governance.sh` (60 s, includes a 20 s voting period)

- One proposal, two messages:
  - `celestia.pqaccount.v1.MsgUpdateParams` sets `ml_dsa65_enabled = true`.
  - `cosmos.consensus.v1.MsgUpdateParams` sets
    `validator.pub_key_types = [ed25519, ml_dsa_65]`.
- Enabling validators is one-way. The param filter rejects removing
  `ml_dsa_65` later, because the next power change of an ML-DSA validator
  would halt the chain.
- On mainnet the two can be separate proposals with separate preconditions
  (wallets for users; light clients, IBC, signers and Fibre for validators).

### 4. `./04-rotate-validator.sh` (90 s)

- `tx staking rotate-cons-pub-key` executes at height H.
- The validator set changes at **H+2**: celestia-core applies validator updates
  two blocks later.
- Commits H and H+1 are signed by the Ed25519 key (64-byte signatures); from
  H+2 the standby signs with ML-DSA-65 (3,309-byte signatures).
- Then we stop the original node. The chain keeps going: only the standby
  signs now. No missed blocks and no double-sign risk, because only one of the
  two keys is in the set at any height.
- Operator account, delegations and rewards do not change: only the consensus
  key does.

### 5. `./05-mldsa-send.sh` (45 s)

- A `tx bank send` of 10 TIA now succeeds, with `--gas auto`. The balance
  lines show pq down 10.4 TIA (10 TIA sent plus a 0.4 TIA fee) and alice up
  10 TIA.
- The committed tx has a 1,952-byte public key and a 3,309-byte signature
  (secp256k1: 33 and 64). This is the main cost of ML-DSA: larger txs, and
  ~530 KB headers once every validator rotates.

### 6. Wrap up (30 s)

- What landed on main in December: x/pqaccount gate, consensus key rotation,
  ML-DSA-65 consensus keys, celestia-core size limits.
- What this demo needed on top (the PR): the cosmos-sdk pin that charges gas
  for ML-DSA-65 signatures, CLI support for ML-DSA-65 keys, and an `init`
  fix so devnets can pass consensus-params proposals.
- Still open before mainnet governance turns it on: PQHD merged upstream, a
  wallet, Ledger support, light clients and IBC counterparties, remote
  signers, Fibre (PROTOCO-4036).

## Clean up

```bash
./99-stop.sh --clean
```

## If something goes wrong

- Logs: `$DEMO/validator.log` and `$DEMO/standby.log`.
- A step failed half way: run `./99-stop.sh --clean` and start again from step 1.
- Ports in use: another local node is running. Stop it first.
