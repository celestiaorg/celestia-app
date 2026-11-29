# ADR 034: Fast Genesis Sync

## Changelog

- 2026-11-28: Initial draft
- 2026-11-28: Applied an advisor review: parent and child behaviour, what runs at the tip, failure table, downgrade, trust limits, open maintainer decisions
- 2026-11-29: Recorded the maintainer decisions: speedups are catch-up only by default (pebble tuning and async pruning stay on), `db_wal_fsync` defaults to `"auto"` (always on validators); added `celestia-appd config fast-genesis-sync`

## Status

Proposed

All changes described here are open draft pull requests. Nothing is merged or tagged. The PRs were reviewed by automated reviewer agents only; no maintainer has reviewed them yet.

## Summary

Syncing a mainnet node from genesis replays every app version through the multiplexer and is slow. This ADR describes **sync speedups**, which change how blocks are verified, executed and written but not what a node computes, and an opt-in **hybrid path**, which writes recorded store changes instead of executing blocks and checks the app hash at every height against verified headers.

## Glossary

- **Parent:** the `celestia-appd` process. It runs CometBFT for every height and executes blocks itself from v12.
- **Child:** an embedded older binary that executes v1 to v11 blocks ([ADR 022](./adr-022-multi-versioned-state-machine.md)). The v3 child runs v1 to v3.
- **Catching up:** used in two senses.
  - In the parent's CometBFT it means "block sync is running": from start until the switch to consensus.
  - In a child, and for deferred persistence in any binary, it means "the block being executed is more than 10 minutes older than the wall clock".
- **At the tip:** not catching up.
- **Changeset:** the store writes of one block, as recorded by a full node.
- **`expected.tsv`:** the trusted app hash after each height, written by the `fshdr` tool from verified headers.

## Context

Each app version runs in the binary that produced it. App v1 to v3 run in the v3 child (cosmos-sdk v0.46, celestia-core v0.34). App v4 to v11 run in children on cosmos-sdk v0.50, v0.51 and v0.52. As of 2026-11-24 mainnet runs app v10, at about height 16.19M. The upgrade heights are: v2 2,371,495; v3 2,993,220; v4 6,680,340; v5 6,748,822; v6 8,662,013; v8 10,960,600 (v7 was skipped); v9 11,771,699; v10 15,116,659.

These binaries were tuned for the tip, where a block arrives every few seconds. A node that catches up handles many blocks per second, so per-block costs dominate:

- each block costs about six database fsyncs on the critical path (five in the parent, one in the app);
- every block writes its IAVL nodes, though only the latest state matters while catching up;
- stores commit one after another, and pruning runs inside `Commit`;
- signatures are checked one at a time, and params and validators are decoded again for every block;
- the parent sends v1 to v3 transactions to the child one call at a time;
- the v4 to v8 children run with the inter-block cache off because of a query race ([#7750](https://github.com/celestiaorg/celestia-app/pull/7750)).

### Who benefits, and what history the node keeps

- **Full sync with the speedups.** The node executes every block and, with retention off, keeps every block. Deferred persistence needs `pruning = "everything"`, so no historical app state is kept. With the recommended `indexer = "null"`, `/tx_search` and `/block_search` return nothing for the synced range until the node reindexes.
- **Hybrid path.** The node gets a verified app state at a height `H`, but no blocks below `H`, and it did not execute those transitions unless the operator runs the optional re-execution.
- **State sync** stays the fastest way to a working node, from someone else's snapshot and without history.

## Decision

1. Add sync speedups on every release line that an embedded binary uses. None may change state transitions, events, gas or any consensus-visible bytes. A speedup that carries risk gets a node-local option.
2. Speedups are active only while catching up by default, so a node at the tip runs the stock code paths. Two exceptions are fixed at start and harmless at the tip, and stay on: pebble tuning and async pruning. `[performance] speedups` and `[blocksync] speedups` (`"catchup"`, `"always"`, `"off"`) change this per node.
3. `db_wal_fsync` defaults to `"auto"`: a node that signs blocks always fsyncs; other nodes skip database WAL fsyncs only while catching up.
4. Ship the hybrid path as operator tooling in `tools/fastsync`, outside the state machine. It trusts one root and checks everything else.
5. Test determinism end to end with a docker test that compares a node with every speedup on against a node with every speedup off.
6. One command, `celestia-appd config fast-genesis-sync`, writes every recommended sync setting into `config.toml` and `app.toml`.
7. Deliver the work on `prototype/fast-genesis-sync*` branches. Maintainers merge them later.

## Detailed Design

### Components

`config.toml` options are read by the parent's CometBFT. `app.toml` options are in the `[performance]` section and are read by the binary that executes the block; the children share the parent's home directory. A missing key means its default. "At the tip" says whether the speedup still runs once the node has caught up, with the default `speedups = "catchup"`.

| Component | Option (default) | At the tip | PRs |
|---|---|---|---|
| Store: parallel commit, async pruning, deferred persistence | `parallel-commit` (`true`), `async-pruning` (`true`, v4+), `deferred-persistence` (`"sync"`), `deferred-flush-interval` (100) | Parallel commit: no. Async pruning: yes (it only changes when pruning runs). Deferred persistence: no | iavl [#2](https://github.com/celestiaorg/iavl/pull/2), [#3](https://github.com/celestiaorg/iavl/pull/3), [#5](https://github.com/celestiaorg/iavl/pull/5); cosmos-sdk v0.46 [#216](https://github.com/celestiaorg/cosmos-sdk/pull/216), [#229](https://github.com/celestiaorg/cosmos-sdk/pull/229), [#230](https://github.com/celestiaorg/cosmos-sdk/pull/230); v0.50 [#264](https://github.com/celestiaorg/cosmos-sdk/pull/264) to [#267](https://github.com/celestiaorg/cosmos-sdk/pull/267), [#272](https://github.com/celestiaorg/cosmos-sdk/pull/272), [#274](https://github.com/celestiaorg/cosmos-sdk/pull/274); v0.51 [#268](https://github.com/celestiaorg/cosmos-sdk/pull/268) to [#271](https://github.com/celestiaorg/cosmos-sdk/pull/271), [#273](https://github.com/celestiaorg/cosmos-sdk/pull/273), [#275](https://github.com/celestiaorg/cosmos-sdk/pull/275); v0.52 [#219](https://github.com/celestiaorg/cosmos-sdk/pull/219), [#220](https://github.com/celestiaorg/cosmos-sdk/pull/220), [#226](https://github.com/celestiaorg/cosmos-sdk/pull/226), [#227](https://github.com/celestiaorg/cosmos-sdk/pull/227), [#276](https://github.com/celestiaorg/cosmos-sdk/pull/276); main [#228](https://github.com/celestiaorg/cosmos-sdk/pull/228), [#234](https://github.com/celestiaorg/cosmos-sdk/pull/234) to [#236](https://github.com/celestiaorg/cosmos-sdk/pull/236), [#277](https://github.com/celestiaorg/cosmos-sdk/pull/277) |
| Execution caches | `execution-caches` (`true`) | No | cosmos-sdk v0.46 [#217](https://github.com/celestiaorg/cosmos-sdk/pull/217), [#237](https://github.com/celestiaorg/cosmos-sdk/pull/237), [#238](https://github.com/celestiaorg/cosmos-sdk/pull/238); v0.50 [#258](https://github.com/celestiaorg/cosmos-sdk/pull/258); v0.51 [#222](https://github.com/celestiaorg/cosmos-sdk/pull/222); v0.52 [#221](https://github.com/celestiaorg/cosmos-sdk/pull/221); main [#251](https://github.com/celestiaorg/cosmos-sdk/pull/251) (each with stacked follow-ups) |
| Signature pre-verification | `signature-preverify` (`true`) | No (v1 to v3 blocks only) | cosmos-sdk [#213](https://github.com/celestiaorg/cosmos-sdk/pull/213); app [#8745](https://github.com/celestiaorg/celestia-app/pull/8745) |
| DeliverTx batching | `delivertx-batch` (`true`) | No (v1 to v3 blocks only; the parent gates it) | app [#8746](https://github.com/celestiaorg/celestia-app/pull/8746); celestia-core [#3796](https://github.com/celestiaorg/celestia-core/pull/3796) |
| Sync-only inter-block cache | `inter-block-cache` (`"off"`) | Opt-in; v4 to v8 children only | app [#8809](https://github.com/celestiaorg/celestia-app/pull/8809) |
| Parallel commit verification | `parallel_commit_verify` (`true`), `[blocksync] speedups` (`"catchup"`) | No; turned off before the switch to consensus | celestia-core [#3775](https://github.com/celestiaorg/celestia-core/pull/3775), [#3801](https://github.com/celestiaorg/celestia-core/pull/3801), [#3776](https://github.com/celestiaorg/celestia-core/pull/3776) |
| ed25519 verification cache | none (no off switch) | Only while the v3 child runs, which is never at the tip of a network on v4 or later | celestia-core [#3795](https://github.com/celestiaorg/celestia-core/pull/3795) |
| Block requesters | `[blocksync] max_requesters` (40, unchanged) | Block sync only | celestia-core [#3803](https://github.com/celestiaorg/celestia-core/pull/3803), [#3799](https://github.com/celestiaorg/celestia-core/pull/3799) |
| WAL fsync while catching up | `[storage] db_wal_fsync` (`"auto"`) | No; a validator never skips. Child: see below | celestia-core [#3819](https://github.com/celestiaorg/celestia-core/pull/3819), [#3822](https://github.com/celestiaorg/celestia-core/pull/3822), [#3848](https://github.com/celestiaorg/celestia-core/pull/3848), [#3849](https://github.com/celestiaorg/celestia-core/pull/3849); app [#8832](https://github.com/celestiaorg/celestia-app/pull/8832), [#8836](https://github.com/celestiaorg/celestia-app/pull/8836) (children [#8837](https://github.com/celestiaorg/celestia-app/pull/8837) to [#8845](https://github.com/celestiaorg/celestia-app/pull/8845)) |
| Pebble tuning and shared cache | `[storage] pebble_tuning` (`true`), `pebble_cache_size_mb` (0 = auto) | Yes (no format change; memory bounded by the reserve); the node's DBs only, not the app DB | celestia-core [#3821](https://github.com/celestiaorg/celestia-core/pull/3821), [#3824](https://github.com/celestiaorg/celestia-core/pull/3824) |
| Catch-up gate | `[performance] speedups` (`"catchup"`), `[blocksync] speedups` (`"catchup"`) | Decides the rows above | cosmos-sdk [#303](https://github.com/celestiaorg/cosmos-sdk/pull/303) to [#307](https://github.com/celestiaorg/cosmos-sdk/pull/307); celestia-core [#3848](https://github.com/celestiaorg/celestia-core/pull/3848), [#3849](https://github.com/celestiaorg/celestia-core/pull/3849); app [#8836](https://github.com/celestiaorg/celestia-app/pull/8836) (children [#8837](https://github.com/celestiaorg/celestia-app/pull/8837) to [#8845](https://github.com/celestiaorg/celestia-app/pull/8845)) |
| Sync config command | `celestia-appd config fast-genesis-sync [--dry-run]` | n/a | app [#8836](https://github.com/celestiaorg/celestia-app/pull/8836) (children [#8837](https://github.com/celestiaorg/celestia-app/pull/8837) to [#8845](https://github.com/celestiaorg/celestia-app/pull/8845)) |
| Parity share arena | none | Yes | rsmt2d [#472](https://github.com/celestiaorg/rsmt2d/pull/472) |
| Fixes found on the way | none | Yes | privval directory fsync celestia-core [#3820](https://github.com/celestiaorg/celestia-core/pull/3820), [#3823](https://github.com/celestiaorg/celestia-core/pull/3823); app [#8781](https://github.com/celestiaorg/celestia-app/pull/8781), [#8795](https://github.com/celestiaorg/celestia-app/pull/8795); cosmos-sdk [#240](https://github.com/celestiaorg/cosmos-sdk/pull/240) |
| Changeset recorder and applier | env `CELESTIA_CHANGESET_OUT` (unset) | Only when set | cosmos-sdk v0.46 [#218](https://github.com/celestiaorg/cosmos-sdk/pull/218), [#301](https://github.com/celestiaorg/cosmos-sdk/pull/301), [#231](https://github.com/celestiaorg/cosmos-sdk/pull/231), [#232](https://github.com/celestiaorg/cosmos-sdk/pull/232), [#302](https://github.com/celestiaorg/cosmos-sdk/pull/302), [#233](https://github.com/celestiaorg/cosmos-sdk/pull/233); v0.50 to main [#283](https://github.com/celestiaorg/cosmos-sdk/pull/283) to [#300](https://github.com/celestiaorg/cosmos-sdk/pull/300) |
| Hybrid tools | not a node option | n/a | app [#8804](https://github.com/celestiaorg/celestia-app/pull/8804) to [#8808](https://github.com/celestiaorg/celestia-app/pull/8808), [#8810](https://github.com/celestiaorg/celestia-app/pull/8810), [#8811](https://github.com/celestiaorg/celestia-app/pull/8811), [#8828](https://github.com/celestiaorg/celestia-app/pull/8828) to [#8831](https://github.com/celestiaorg/celestia-app/pull/8831), [#8833](https://github.com/celestiaorg/celestia-app/pull/8833), [#8834](https://github.com/celestiaorg/celestia-app/pull/8834) |
| Determinism test, operator guide | n/a | n/a | app [#8792](https://github.com/celestiaorg/celestia-app/pull/8792), [#8780](https://github.com/celestiaorg/celestia-app/pull/8780) |

The children v3 to v11 and the parent carry these changes on integration branches, mostly as dependency pin bumps plus wiring.

### Catch-up gate

Each binary decides once per block, at the block's start, whether it is catching up, stores the answer and reads it until `Commit`. The gate only picks between byte-identical paths, it is written only at block start on the ABCI goroutine, and every switch is logged with its height.

- **Parent.** The multiplexer reads `ConsensusReactor().WaitSync()` (block sync running) once at the start of each `FinalizeBlock`. It passes the value to the native v12 app (`BaseApp.SetCatchingUp`, which replaces the block-age rule) and uses it for DeliverTx batching to the v3 child. Without a node (gRPC-only, or during the handshake) the node is not catching up. CometBFT turns parallel commit verification off in the block sync reactor before it switches to consensus. The gate is block sync only: blocks the node still catches up on after the switch, through the propagation reactor, run without the speedups.
- **Children.** They have no CometBFT, so they keep the block-age rule: on v4 and later catching up starts at a block over 10 minutes old and ends at a block under a minute old; on v1 to v3 a single 10-minute threshold.
- **Effective setting:** a per-feature key and (`speedups = "always"` or (`speedups = "catchup"` and catching up)). `speedups = "off"` also turns deferred persistence off.

Pebble tuning and async pruning are not gated. Both are fixed at start: pebble tuning changes no on-disk format and its memory is bounded by the reserve, and async pruning runs the same pruning code at a different time and never touches the latest version.

### `celestia-appd config fast-genesis-sync`

The command writes the recommended sync settings, keeping comments and every other setting, backs up each changed file and prints every change; `--dry-run` writes nothing. It sets `db_wal_fsync = "auto"` (replacing an explicit `"catchup"` written by older builds, keeping an explicit `"always"`), both `speedups = "catchup"` with the per-feature keys on, `parallel_commit_verify`, `max_requesters = 160`, `indexer = "null"`, `pruning = "everything"`, `min-retain-blocks = 0`, `snapshot-interval = 0`, `iavl-disable-fastnode = true`, `deferred-persistence = "sync"` and `inter-block-cache = "sync-only"`. A file whose settings are already in place is not rewritten or backed up, and both files are checked for concurrent edits before either is replaced. `iavl-disable-fastnode` should stay on after catching up: turning it off makes the next start build the fast-node index for the whole state. Golden files lock its output.

### Caches and deferred persistence

- **Execution caches** reuse a decoded value only when the raw store bytes are identical. The store is still read, so gas is unchanged.
- **Signature pre-verification** caches only valid `(pubkey, sign bytes, signature)` triples and is reset every block.
- **The ed25519 cache** keys on `sha256(pubkey || sig || msg)`, caches only successes (about 25 MB at most) and has no off switch.
- **The sync-only inter-block cache.** In the v4 to v8 children a concurrent reader (CheckTx, Simulate, a query) can leave a stale value in the cache during `FinalizeBlock`, and the next block computes a wrong app hash. In `"sync-only"` mode the child installs the cache and, in the same code path, refuses CheckTx, ABCI queries (except `/p2p/` filters), all gRPC and REST, Simulate and snapshots. Block execution is then the only reader, as in the v3 child and v9 and later. The refusals are a deny list: a missed entry point would fork that one node, which would need a re-sync. Do not use the mode on a network whose live version is v4 to v8. A prototype measured about 21% more blocks per second in the v6 era (a prototype number).
- **Deferred persistence** needs `pruning = "everything"` in practice; on v1 to v3 also snapshots off and IAVL lazy loading off. Up to `deferred-flush-interval` blocks of IAVL nodes stay in memory, and about 4 million unflushed nodes (1 to 2 GB) force an earlier flush. On SIGTERM the store flushes within the 6 seconds the multiplexer waits before it kills a child. After a crash the node replays at most `deferred-flush-interval` blocks, so block retention must exceed the interval. No restart is needed at upgrades: at v4 the child runs one block with per-block writes, collapses the IAVL v0.19 trees to the latest version and turns the mode on; later binaries load it on.

### `db_wal_fsync`: parent and child

The first prototype used literal `pebble.NoSync`. pebble keeps NoSync records in a user-space buffer, so even a process kill loses them; a test node then failed to start because its state store was behind its block store. The design keeps every write as `pebble.Sync` and changes only the WAL fsync, on pebble DBs only:

- A `vfs.FS` wrapper makes `Sync` a no-op on `*.log` files while a process-wide flag is set. Every write still reaches the kernel before it returns. sstables, MANIFEST and directory fsyncs are unchanged.
- Closing a WAL that skipped a sync always fsyncs it, so only the newest WAL of a DB can have an unsynced tail. After a power loss each DB keeps a prefix of its writes.
- A crash marker holds the OS boot ID while fsyncs are skipped. Same boot: only the process died, so the node fsyncs the WALs and starts. Other boot: the node refuses to start.

**Mode.** `"auto"` (the default; empty means auto) resolves to `"always"` when `priv_validator_laddr` is set or the node's key is in the validator set, and to `"catchup"` otherwise. The node checks at start and after every block it block syncs. Once it is a validator it clears the flag, runs the barrier below and keeps `"always"` until the process exits. `"catchup"` and `"always"` are honoured as set.

**Parent.** With `"catchup"` the flag is on while block sync runs. Before the switch to consensus, the reactor clears the flag, fsyncs every open WAL and only then removes `data/db_wal_fsync_skipped`. If that fsync fails, the parent panics. `Node.OnStop` runs the same barrier. At the tip the parent fsyncs as stock does.

**Child.** Each v3 to v11 child applies the same setting to its pebble app DB. Before starting a child the multiplexer resolves the mode (`node.ResolveDBWALFsync` before the node exists, `Node.CurrentDBWALFsync` while it runs) and passes it in `CELESTIA_DB_WAL_FSYNC`. With `always` the child never skips. With `catchup`, or without the variable, it skips the WAL fsync while the block it executes is more than 10 minutes old, with its own marker `data/app_db_wal_fsync_skipped`. At the first younger block, or on close, it fsyncs and removes the marker; if that fails it only logs an error. The parent checks the child's marker at start and after it stops a child. So after a chain halt longer than 10 minutes, the first block after the restart is committed with the app DB WAL fsync skipped; the next block makes it durable.

An empty validator set (before `InitChain`, as in Celestia genesis files) makes CometBFT resolve `always`. For a node with no saved state whose genesis lists no consensus validators (and with `"auto"` and no `priv_validator_laddr`), the multiplexer then reads the genesis gentxs and exported staking validators: `catchup` if the local consensus key is in neither, `always` if it is there or anything fails to parse. A non-validator syncing from genesis thus runs the v3 child with the block-age rule; a key that joins the set later in history signs only at the tip, where that rule fsyncs every write. A restart resolves from the stored validator set. A key that joins the validator set while a child runs takes effect for the app DB at the next child start; until then the child keeps the block-age rule.

**Validators.** With `"auto"` a validator never skips a WAL fsync. The setting does not touch `priv_validator_state.json` or `cs.wal`, which have their own fsyncs. It does not weaken double-sign protection, provided `priv_validator_state.json` is preserved: never delete or reset it during recovery. With an explicit `"catchup"`, a restarting validator block syncs first and is exposed to the power-loss case while it catches up.

**Boot-ID limits.** Boot IDs exist on Linux only; elsewhere any leftover marker refuses start. A data loss without a reboot (a restored disk snapshot, a forced volume detach, a disk I/O error) keeps the boot ID, so the node starts without a warning. A disk moved to another machine with a marker on it is refused.

#### Failure table

| Event | Parent | Child |
|---|---|---|
| Process kill (panic, SIGKILL, OOM) | Nothing is lost; every write reached the kernel. Same-boot marker: fsync and start. | Nothing is lost at the DB level. With deferred persistence, unflushed blocks are recomputed: the store is repaired and up to `deferred-flush-interval` blocks are replayed. |
| Power loss or kernel crash while catching up | Validator with `"auto"`: stock behaviour. Otherwise the DBs may be out of order with each other and the node refuses to start. Recovery: `rollback`, re-sync from a snapshot, or one start with `--accept_unsynced_db_crash`. | Validator with `"auto"` (child started with `always`): stock behaviour. Otherwise the app DB may lose its tail or be out of order with the parent's DBs; the parent and the child refuse to start; same recovery. |
| Power loss at the tip | Stock behaviour. | Stock behaviour, except the window below. |
| Chain halt over 10 minutes, then restart | Validator with `"auto"`: no skipped fsync. Otherwise block sync runs first, so the flag is on until the switch to consensus. | Validator with `"auto"`: the restarted child gets `always`. Otherwise the first resumed block is committed with its WAL fsync skipped; a power loss in that window is the case above. |

### Hybrid path: verified changesets

```mermaid
flowchart LR
    R[Recorder<br/>full node] --> B[Changeset bundle<br/>+ signed manifest]
    H[RPCs / block store] --> F[fshdr<br/>verify headers]
    F --> E[expected.tsv]
    B --> A[cstool46 / cstool50<br/>apply + check app hash]
    E --> A
    A --> S[fsboot<br/>bootstrap CometBFT]
    S --> N[Block sync<br/>full execution]
```

1. **Record.** A full node syncing from genesis with `CELESTIA_CHANGESET_OUT` set writes each block's store changes; the children inherit the variable. Recording does not change the app hash. A write error panics before the commit info is written, so the node halts instead of skipping a block.
2. **Sign.** `manifest build` hashes every file and refuses gaps and stray files. `manifest verify` checks the ed25519 signature before it parses anything.
3. **Verify headers.** `fshdr verify` anchors one recent header and checks the hash chain down to height 1; `fshdr forward` checks commits and validator sets up from a trusted header. One codec covers every height, because header and vote encodings are identical in the v0.34 and v0.38 cores. Both write `expected.tsv`. Operators must produce it locally and never download one; its header line is not a signature.
4. **Apply.** `cstool46` (v1 to v3) and `cstool50` (v4 and later) check the app hash after every height against `expected.tsv`, and first check the DB's latest commit. A height without a trusted row is not applied. A mismatch rolls the height back and exits 2, a panic exits 3, and the scripts then mark the DB as poisoned.
5. **Bootstrap.** `fsboot` writes the CometBFT state and block store at `H`, the same bytes as the stock `bootstrap-state`, checked against a verified header.
6. **Re-execute (optional).** Run a stock node over each segment between saved checkpoints, on separate machines if needed.

**Trust model.**

- The operator trusts one root and the binaries they built. With `fshdr verify` the root is a recent header (a light-client trust root or a hash obtained out of band), and the hash chain authenticates every older header. `fshdr forward` from an old root relies on long-ago validator keys, which could sign a fake history (a long-range attack); prefer `verify`. A root at genesis is not implemented.
- RPC servers, block stores, changeset files and the bundle host are untrusted, and every value a header covers is checked. Two are not covered:
  - **Consensus params.** The header hash covers only block max bytes and max gas. When the home holds the app DB, `fsboot` compares the params with those stored at `H` (#8810), which closes the gap for the hybrid path.
  - **Proposer priorities.** `fsboot` checks they name header `H`'s proposer and by default needs two agreeing RPC servers, which one operator could run. A wrong value cannot change the app state; we expect the worst case to be a node that rejects valid proposals until it is bootstrapped again.
- The manifest only fails a bad bundle early; its signer and key distribution are not defined yet. A malicious bundle cannot pass the app hash check, so it can only stop the run.
- Escape hatches print warnings: `-allow-unverified` (synthetic input only), `-allow-single-source`, `-no-app-params-check`.
- Without step 6 the transitions below `H` were not executed locally, so a bug shared by more than 2/3 of validators would not be caught.

### Determinism and consensus safety

No change alters proto definitions, transaction encoding or block validity, so nothing needs a version gate (INV-6, INV-7). Every option is node-local and never enters state, so nodes with different settings compute the same results.

INV-1 forbids several things in ABCI-reachable code. These changes use some of them, and none reaches state, events or gas:

| Use | Where | Why it is safe |
|---|---|---|
| Wall clock | Deferred persistence, child WAL flag | Decides only when data is written. |
| Goroutines | Parallel commit, parallel signature checks, async pruning | Parallel commit assembles results in store-key order. Signature checks give the same accept or reject. Pruning removes old versions only. |
| Config and env reads | `[performance]`, `[storage]`, `CELESTIA_CHANGESET_OUT`, `CELESTIA_DB_WAL_FSYNC` | Change speed or I/O, not results. |
| Catch-up signal | Block sync state (parent), wall clock (children) | Read once at block start; selects between byte-identical paths. |
| File I/O in `Commit` | Changeset recorder | Write-only. A failure panics before the commit info is written, so the node halts rather than diverges. |

For INV-2, INV-4 and INV-5: config values are validated at startup, caches have fixed bounds, `max_requesters` is capped at 1000, and the tools bound response sizes, refuse unsafe file names and turn panics into exit codes. For INV-3: block sync still verifies every commit. The hybrid path checks app hashes against headers authenticated by the hash chain (`verify`) or by +2/3 commits (`forward`), never against a recorded hash alone.

**Testing.** The docker e2e test (#8792) syncs a v2 to v12 chain from genesis with every speedup on, kills the node mid-sync and restarts it. It then compares block hashes, app hashes and the full `/block_results` (results, gas, events) at every height with a node that has every speedup off. Every run passed; the latest covered heights 1 to 1035 with all nine patched children. Gaps: the test is not nightly (a run takes about 20 minutes); it does not yet cover `db_wal_fsync`, the sync-only cache or the recorder; there is no `fail.Fail()` crash matrix with the WAL flag on, no power-cut test across the parent's and the child's DBs, and no multiplexer cgroup kill test; and no mainnet replay has been compared with a stock node.

### Downgrade and rollback

- **History deletion is permanent.** A deferred DB holds one version: the v4 collapse deletes older versions, and `"always"` prunes to one version on start. App state cannot be rolled back past the last flush. On v4 and later `rollback` moves CometBFT state to a height at or above it; on v1 to v3 it asks for `rollback --cometbft-only`. `rollback` also clears the WAL fsync markers.
- **Back to stock binaries.** Stop the node cleanly first: that flushes the store, runs the WAL barrier and removes the markers. After a crash, start the patched binary once so it repairs the store, then stop it cleanly. A stock binary on a DB left mid-flush is not tested, and stock binaries skip the boot-ID check.
- **Memory.** The shared pebble cache is `clamp((RAM - reserve) * 2/5, 256 MiB, 64 GiB)`, with RAM capped by cgroup limits and a 20 GiB default reserve; the node's worst case is about twice the cache plus 2.5 GiB. Block sync holds up to `max_requesters` blocks.

### Rollout

1. Every reviewed change is on `prototype/fast-genesis-sync` (with a `-<line>` suffix where a repo has several lines) in each repo: celestia-app, celestia-core, cosmos-sdk, iavl and rsmt2d. These branches hold the exact commits the pins use, so every pseudo-version stays valid.
2. The celestia-app prototype branch, with every pin on a prototype branch, passes the docker e2e test. The original PRs are closed with a comment naming the branch and commit. Maintainers merge the prototype branches later.
3. Tag the iavl fork, the SDK lines and the core lines, replace every pseudo-version pin, release the patched children and point the `Makefile` at them. Until then releases embed unpatched children, which ignore the new options.

Excluded: `blocksync-events-off` (it changes `/block_results`), the block sync pipeline (celestia-core #3802, #3798; no gain shown), celestia-core #3800, rsmt2d #473 and iavl [#4](https://github.com/celestiaorg/iavl/pull/4).

## Alternative Approaches

- **Literal `pebble.NoSync`.** Rejected: a process kill loses buffered writes and leaves the DBs out of order.
- **Fsync only on graceful stop.** Not enough: it does not cover panics or SIGKILL, and the tx_index DB is never closed.
- **Dropping only redundant fsyncs.** The two indexer fsyncs are not needed for recovery, but the other four order writes across DBs and must stay. The gain would be small.
- **State sync.** Fast, but the node starts from someone else's snapshot and has no history.
- **Trusting the bundle publisher.** Simpler, but every consumer would trust one party.
- **Shipping every commit with the bundle.** A full forward check needs about 130 GB of commits (an estimate). The hash chain from one recent header gives the same app hash guarantee with headers only (3 to 4 GB packed, also an estimate).

## Consequences

### Positive

- Faster genesis sync in every era, without changing what any node computes.
- Each risky speedup can be turned off with one option.
- The hybrid path gives a verified starting state from one trust root, with optional full re-execution.

### Negative

- A large surface: five SDK release lines, three core lines, the iavl fork and nine children, each needing tags and release work.
- More options for operators to understand.
- A node that syncs many blocks runs different code paths from one at the tip; a bug in a speedup shows up only while catching up. The e2e test compares both against stock.
- A power loss during catch-up can leave a node that needs a rollback or a re-sync.
- Deferred persistence removes app-state rollback and historical queries while syncing.
- In `"sync-only"` mode a v4 to v8 child serves no queries or transactions.

### Neutral

- The prototype changeset bundle is about 102 GB, and someone has to host it.

## Decided

- **Speedups at the tip (2026-11-29).** Catch-up only by default: parallel commit, execution caches, signature pre-verification, DeliverTx batching and parallel commit verification turn off once the node has caught up (`speedups = "catchup"`). Pebble tuning and async pruning stay on: they are fixed at start and harmless or better at the tip. The ed25519 cache has no switch and runs only in the v3 child. `speedups = "always"` restores the earlier proposal per node.
- **`db_wal_fsync` for validators (2026-11-29).** Default `"auto"`: `"always"` when the node signs blocks (remote signer, or its key in the validator set, checked at start and after each block-synced block), `"catchup"` otherwise. The children get the resolved mode from the multiplexer.

## Open Questions

- **Merge gate.** Proposed: a mainnet replay with the prototype branches compared with a stock node on `/block_results`, plus e2e coverage of `db_wal_fsync`, the sync-only cache and the recorder.
- **Phase 2 mainnet test.** A full mainnet sync with recording on and a real v3 to v4 switch is still to be run.
- **Speed table.** The final code is not measured yet, so the guide's speed table stays empty, and the `max_requesters` default waits for it.
- **Hosting.** Undecided; [#8830](https://github.com/celestiaorg/celestia-app/pull/8830) compares the options. The prototype bundle stays in a private bucket for now. The manifest signer and key distribution are undecided too.
- **State sync limit.** A node started from a snapshot may stay in per-block mode. iavl #4 fixes it but needs a rebase. Genesis sync is not affected.
- **Genesis trust root.** Verifying from the genesis validator set is not implemented.

## References

- Operator guide: [celestia-app#8780](https://github.com/celestiaorg/celestia-app/pull/8780)
- Docker e2e determinism test: [celestia-app#8792](https://github.com/celestiaorg/celestia-app/pull/8792)
- [ADR 022: Multi-Versioned State Machine](./adr-022-multi-versioned-state-machine.md)
- Issues: [celestia-app#8778](https://github.com/celestiaorg/celestia-app/issues/8778) (systemd `KillMode`), [celestia-app#8779](https://github.com/celestiaorg/celestia-app/issues/8779) (halt child), [celestia-core#3793](https://github.com/celestiaorg/celestia-core/issues/3793) (prune stall), [celestia-core#3794](https://github.com/celestiaorg/celestia-core/issues/3794) (pebble disk growth)
- `docs/ai/invariants.md`
