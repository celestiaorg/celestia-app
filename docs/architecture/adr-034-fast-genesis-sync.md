# ADR 034: Fast Genesis Sync

## Changelog

- 2026-11-28: Initial draft

## Status

Proposed

All changes described here are open draft pull requests. Nothing is merged or tagged.

## Summary

Syncing a Celestia mainnet node from genesis replays every app version through the multiplexer and takes a long time. This ADR groups two kinds of work that make it faster:

1. **Sync speedups.** Changes to how blocks are verified, executed and written while a node catches up. They never change what a node computes. Most are on by default, and each risky one has a node-local option to turn it off.
2. **A hybrid path.** An opt-in tool that writes recorded store changes into the application DB instead of executing blocks. It checks the app hash at every height against verified headers, then hands over to normal block sync.

The work spans celestia-app, cosmos-sdk (five lines), celestia-core (three lines), the iavl fork, rsmt2d and the patched children v3 to v11 that the multiplexer embeds.

## Context

A multiplexer node that syncs from genesis runs each app version in the binary that produced it ([ADR 022](./adr-022-multi-versioned-state-machine.md)). App v1 to v3 run in the embedded v3 child (cosmos-sdk v0.46, celestia-core v0.34). App v4 to v11 run in children on cosmos-sdk v0.50, v0.51 and v0.52. From v12 the parent executes blocks itself. The parent's CometBFT runs block sync for every height.

These binaries were tuned for a node at the tip, which handles one block every few seconds. A node that catches up handles many blocks per second, and per-block costs dominate:

- each block costs several database fsyncs on the critical path, in the parent and in the child;
- every block writes its IAVL nodes to disk, even though only the latest state matters while catching up;
- stores commit one after another, and pruning runs inside `Commit`;
- signatures are verified one at a time, and decoded params and validators are decoded again for every block;
- the parent sends v1 to v3 transactions to the child one call at a time;
- the v4 to v8 children run with the inter-block cache off because of a query race ([#7750](https://github.com/celestiaorg/celestia-app/pull/7750)).

State sync avoids replay, but it starts from a snapshot that someone else produced. Some operators need a node that has its own history from genesis, for example archive nodes, indexers and auditors.

The mainnet upgrade heights are: v2 2,371,495; v3 2,993,220; v4 6,680,340; v5 6,748,822; v6 8,662,013; v8 10,960,600 (v7 was skipped); v9 11,771,699; v10 15,116,659.

## Decision

1. Add sync speedups at every layer, on every line that an embedded binary uses. None of them may change state transitions, events, gas or any consensus-visible bytes. A speedup that carries risk gets a node-local option, so operators can turn it off.
2. Make speedups that trade durability for speed active only while the node is catching up. At the tip the node behaves as stock.
3. Ship the hybrid path as operator tooling in `tools/fastsync`, outside the state machine. It trusts one root (a header hash or a light-client trust root) and checks everything else.
4. Prove determinism end to end: a docker test syncs a v2 to v12 chain with every speedup on and compares it with a node that has every speedup off.
5. Deliver the work on `feature/fast-genesis-sync*` branches in each repo. Maintainers merge them later.

## Detailed Design

### Sync speedups

The tables list each speedup, its option and its default. `config.toml` options are read by the parent's CometBFT and apply to every era. `app.toml` options are in the `[performance]` section and are read by the binary that executes the block. The children share the parent's home directory, so one `app.toml` serves every era. A missing key means its default.

#### Execution and storage (`app.toml`)

| Speedup | Option (default) | What it does | Pull requests |
|---|---|---|---|
| Deferred persistence | `deferred-persistence` (`"sync"`), `deferred-flush-interval` (100) | Keeps new IAVL nodes in memory while catching up and writes them every N blocks. At the tip it flushes and writes every block. | iavl [#2](https://github.com/celestiaorg/iavl/pull/2), [#3](https://github.com/celestiaorg/iavl/pull/3), [#5](https://github.com/celestiaorg/iavl/pull/5); cosmos-sdk v0.46 [#229](https://github.com/celestiaorg/cosmos-sdk/pull/229), [#230](https://github.com/celestiaorg/cosmos-sdk/pull/230); v0.52 [#220](https://github.com/celestiaorg/cosmos-sdk/pull/220), [#226](https://github.com/celestiaorg/cosmos-sdk/pull/226), [#227](https://github.com/celestiaorg/cosmos-sdk/pull/227); main [#234](https://github.com/celestiaorg/cosmos-sdk/pull/234), [#235](https://github.com/celestiaorg/cosmos-sdk/pull/235), [#236](https://github.com/celestiaorg/cosmos-sdk/pull/236); collapse fix [#274](https://github.com/celestiaorg/cosmos-sdk/pull/274) to [#277](https://github.com/celestiaorg/cosmos-sdk/pull/277) |
| Parallel commit | `parallel-commit` (`true`) | Writes, hashes and commits the stores in parallel. | cosmos-sdk [#216](https://github.com/celestiaorg/cosmos-sdk/pull/216), [#264](https://github.com/celestiaorg/cosmos-sdk/pull/264), [#219](https://github.com/celestiaorg/cosmos-sdk/pull/219), [#228](https://github.com/celestiaorg/cosmos-sdk/pull/228) |
| Async pruning | `async-pruning` (`true`) | Prunes old IAVL versions in the background, not inside `Commit`. v4 and later. | Same PRs as parallel commit |
| Execution caches | `execution-caches` (`true`) | Caches decoded params and validators (and bech32 addresses on v1 to v3). The store is still read, so gas is unchanged. | cosmos-sdk [#217](https://github.com/celestiaorg/cosmos-sdk/pull/217), [#237](https://github.com/celestiaorg/cosmos-sdk/pull/237), [#238](https://github.com/celestiaorg/cosmos-sdk/pull/238), [#251](https://github.com/celestiaorg/cosmos-sdk/pull/251) and its ports |
| Signature pre-verification | `signature-preverify` (`true`) | Verifies a block's secp256k1 signatures in parallel before execution and caches the valid ones. The cache never changes accept, reject or gas. v1 to v3. | cosmos-sdk [#213](https://github.com/celestiaorg/cosmos-sdk/pull/213); app [#8745](https://github.com/celestiaorg/celestia-app/pull/8745) |
| DeliverTx batching | `delivertx-batch` (`true`) | The parent sends all transactions of a v1 to v3 block to the child in one call. It probes the child first, so an unpatched child gets per-transaction calls. | app [#8746](https://github.com/celestiaorg/celestia-app/pull/8746); celestia-core [#3796](https://github.com/celestiaorg/celestia-core/pull/3796) |
| Sync-only inter-block cache | `inter-block-cache` (`"off"`) | In `"sync-only"` mode a v4 to v8 child turns the cache on and refuses CheckTx, queries, gRPC, Simulate and snapshots, the entry points behind the race. | app [#8809](https://github.com/celestiaorg/celestia-app/pull/8809) |

Deferred persistence turns on only when the block time is more than 10 minutes behind the wall clock and the node keeps no history the mode would delete. In practice that means `pruning = "everything"`. The wall clock decides only when data is written, never what is computed. A DB written in deferred mode holds only the last flushed version, so app state cannot be rolled back past it. After a crash the node repairs the store and replays at most `deferred-flush-interval` blocks.

No restart is needed at upgrades. The v3 child turns the mode on at the first block. At v4 the trees are still in the IAVL v0.19 format, so the v4 child runs one block with per-block writes, collapses the trees to the latest version (iavl #5, cosmos-sdk #274) and turns the mode on. Each later binary loads it on.

#### Verification and block sync (`config.toml`)

| Speedup | Option (default) | What it does | Pull requests |
|---|---|---|---|
| Parallel commit verification | `parallel_commit_verify` (`true`) | Verifies the signatures of large commits on several cores, with the same result as sequential verification. | celestia-core [#3801](https://github.com/celestiaorg/celestia-core/pull/3801), [#3776](https://github.com/celestiaorg/celestia-core/pull/3776), [#3775](https://github.com/celestiaorg/celestia-core/pull/3775) |
| ed25519 verification cache | none (always on, v0.34 only) | Remembers successful ed25519 verifications, for example the IBC client checking the same commit twice. Failures are always recomputed. | celestia-core [#3795](https://github.com/celestiaorg/celestia-core/pull/3795) |
| Block requesters | `[blocksync] max_requesters` (40) | Number of blocks requested ahead. The default is unchanged; valid values are 2 to 1000. | celestia-core [#3803](https://github.com/celestiaorg/celestia-core/pull/3803), [#3799](https://github.com/celestiaorg/celestia-core/pull/3799) |
| WAL fsync while catching up | `[storage] db_wal_fsync` (`"catchup"`) | Skips the fsync of the pebble write-ahead logs while block syncing. See below. | celestia-core [#3819](https://github.com/celestiaorg/celestia-core/pull/3819), [#3822](https://github.com/celestiaorg/celestia-core/pull/3822); app [#8832](https://github.com/celestiaorg/celestia-app/pull/8832) |
| Pebble tuning and shared cache | `[storage] pebble_tuning` (`true`), `pebble_cache_size_mb` (0 = auto) | One block cache shared by every node DB, sized from RAM and cgroup limits, plus bloom filters and more compactions. The on-disk format is unchanged. | celestia-core [#3821](https://github.com/celestiaorg/celestia-core/pull/3821), [#3824](https://github.com/celestiaorg/celestia-core/pull/3824) |
| Parity share arena | none | Allocates all parity shares of a data square extension at once. Output is byte-identical. | rsmt2d [#472](https://github.com/celestiaorg/rsmt2d/pull/472) |

Small fixes found along the way are also included: a privval directory fsync after the atomic state write (celestia-core [#3820](https://github.com/celestiaorg/celestia-core/pull/3820), [#3823](https://github.com/celestiaorg/celestia-core/pull/3823)), a `halt-height` fix for the child (app [#8781](https://github.com/celestiaorg/celestia-app/pull/8781)), `check-version` opening the DB with deferred mode off (app [#8795](https://github.com/celestiaorg/celestia-app/pull/8795)) and an `x/params` data race (cosmos-sdk [#240](https://github.com/celestiaorg/cosmos-sdk/pull/240)).

#### `db_wal_fsync = "catchup"` and why it is safe

Stock CometBFT and the app make about six fsyncs per block on the critical path, one per database barrier. The first prototype used literal `pebble.NoSync`. That is not safe: pebble keeps NoSync records in a user-space buffer, so even a plain process kill loses them. A test node hit this: after a kill, the state store had lost its last records while the block store and app DB were ahead, and the node could not start.

The design keeps every write as `pebble.Sync` and changes only the fsync of WAL files:

- A `vfs.FS` wrapper makes `Sync` a no-op on `*.log` files while a process-wide catch-up flag is set. Every write still reaches the kernel before it returns, so a process crash (panic, SIGKILL, OOM kill) loses nothing. sstables, MANIFEST and directory fsyncs are unchanged.
- Closing a WAL that skipped a sync always fsyncs it. pebble closes the old WAL on every memtable rotation, so only the newest WAL of a DB can have an unsynced tail. After a power loss each DB keeps a prefix of its writes.
- **Barrier.** Before the node switches to consensus, and on stop, it clears the flag and fsyncs every open WAL. Only then does it remove the crash marker. At the tip the node fsyncs as stock does.
- **Boot-ID marker.** Before the first skipped sync the node writes `data/db_wal_fsync_skipped` with the OS boot ID. A marker from the same boot means only the process crashed: the node fsyncs the WALs and starts. A marker from another boot means the OS crashed during catch-up. The DBs may then be out of order with each other, and the node refuses to start. The operator rolls back, re-syncs from a snapshot, or passes `--accept_unsynced_db_crash` once.
- **Validators never double-sign.** The setting does not touch `priv_validator_state.json` or the consensus WAL (`cs.wal`). Both are plain files with their own fsyncs. After any DB loss privval still refuses to sign at or below the last signed height, round and step, so the worst case is liveness, not equivocation.

The remaining risk is a power loss or kernel crash while block syncing, which includes a validator catching up after a restart. The marker detects it but cannot repair it. Operators who cannot accept that set `db_wal_fsync = "always"`. Kill-point and power-loss tests (`vfs.NewStrictMem`) are in #3819. The design was reviewed by an advisor, who required the Close fsync and the barrier described above.

### Hybrid path: verified changesets

The hybrid path replaces block execution for a range of heights with writing recorded store changes. Everything lives in `tools/fastsync` and the SDK `changeset` packages. It is opt-in and never runs inside a normal node.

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

1. **Recorder.** A full node syncing from genesis with `CELESTIA_CHANGESET_OUT=<dir>` writes each block's store changes to files. The children inherit the variable, so one run records every era. Recording does not change the app hash. cosmos-sdk v0.46 [#218](https://github.com/celestiaorg/cosmos-sdk/pull/218), [#301](https://github.com/celestiaorg/cosmos-sdk/pull/301), [#231](https://github.com/celestiaorg/cosmos-sdk/pull/231), [#232](https://github.com/celestiaorg/cosmos-sdk/pull/232), [#302](https://github.com/celestiaorg/cosmos-sdk/pull/302), [#233](https://github.com/celestiaorg/cosmos-sdk/pull/233); v0.50 to main [#283](https://github.com/celestiaorg/cosmos-sdk/pull/283) to [#300](https://github.com/celestiaorg/cosmos-sdk/pull/300). The children only bump their go.mod pins.
2. **Signed bundle manifest.** `manifest build` lists every file with its size, sha256 and height range. It refuses gaps and stray files. `manifest verify` checks a detached ed25519 signature before it parses anything. The manifest protects integrity, so the host does not need to be trusted. App [#8828](https://github.com/celestiaorg/celestia-app/pull/8828), [#8829](https://github.com/celestiaorg/celestia-app/pull/8829).
3. **Header verification (`fshdr`).** One header format covers genesis to the tip: header, commit and vote encodings are byte-identical in the v0.34 and v0.38 cores. `fshdr verify` anchors one header and checks the hash chain down to height 1. `fshdr forward` checks up from a trusted header, including commits and validator sets. Both write `expected.tsv`, the trusted app hash after each height, with a header line naming the chain. App [#8804](https://github.com/celestiaorg/celestia-app/pull/8804) to [#8807](https://github.com/celestiaorg/celestia-app/pull/8807).
4. **Strict appliers.** `cstool46` (app v1 to v3) and `cstool50` (app v4 and later) apply the changesets. They check the app hash after every height against `expected.tsv`. A height without a trusted row is not applied. A mismatch rolls the height back and exits 2; a panic exits 3; the scripts then mark the DB as poisoned. Before applying, each tool checks that the DB's latest commit matches `expected.tsv`. App [#8833](https://github.com/celestiaorg/celestia-app/pull/8833), [#8834](https://github.com/celestiaorg/celestia-app/pull/8834).
5. **Bootstrap (`fsboot`).** Writes the CometBFT state and block store at the target height, the same bytes as the stock `bootstrap-state`. It checks them against a verified header and needs no light client. It requires two agreeing RPC sources unless told otherwise. App [#8808](https://github.com/celestiaorg/celestia-app/pull/8808), [#8810](https://github.com/celestiaorg/celestia-app/pull/8810); scripts [#8811](https://github.com/celestiaorg/celestia-app/pull/8811).
6. **Segment re-execution (optional).** For full verification, save checkpoint homes while applying and run a stock node over each segment. Segments are independent and can run on separate machines. App [#8831](https://github.com/celestiaorg/celestia-app/pull/8831).

**Trust model.**

- The operator trusts one root: a light-client trust height and hash, the same input as state sync, or a header hash obtained out of band. A root at genesis (the genesis validator set from the gentxs) is not implemented yet.
- The operator trusts the binaries they built.
- RPC servers, block stores, changeset files, the bundle host and checkpoint storage are untrusted. Every value taken from them is checked.
- After step 5 the app state matches the committed app hash at every height, but the transitions were not executed locally. A bug shared by more than 2/3 of validators would not be caught. Step 6 closes that gap.
- Proposer priorities and most consensus params are not in any header hash. `fsboot` takes them from its sources, as the stock command does.

### Determinism and consensus safety

Every change was checked against the invariants in `docs/ai/invariants.md`.

- **INV-1 (determinism).** No speedup changes state, events or gas. The wall clock and the catch-up flag decide only when data is written or which entry points are served, never what is computed. Parallel work (commit, signature checks) produces the same results as sequential work. A determinism review found that the v0.46 recorder writes byte-identical files with parallel and sequential commit.
- **INV-2, INV-4, INV-5 (adversarial input, bounds, no panics).** The new inputs are config values, changeset files and RPC responses. Config values are validated at startup. The tools bound response sizes, refuse unsafe file names and symlinks, and turn panics into exit codes. The verification caches have fixed sizes, and `max_requesters` is capped at 1000.
- **INV-3 (2/3 threshold).** Block sync still verifies every commit. The hybrid path checks app hashes against headers signed by +2/3 of the validators, never against a recorded hash alone.
- **INV-6, INV-7 (wire and version gates).** No proto, transaction encoding or block validity rule changes. Nothing needs a version gate because no state transition changes.
- **Node-local knobs.** Every option is local to one node and never enters state. Nodes with different settings compute the same results.

The docker e2e test (app [#8792](https://github.com/celestiaorg/celestia-app/pull/8792)) syncs a chain from genesis through v2 to v12 with every speedup on. It kills the node mid-sync and restarts it. It then compares block hashes, app hashes and the full `/block_results` (results, gas and events) at every height against a node with every speedup off. Every run passed. The latest run covered heights 1 to 1035 with all nine patched children. Deferred persistence carried across every upgrade, from the second v4 block on. `db_wal_fsync`, the sync-only cache and the recorder are not yet covered by that run; the feature branch e2e run adds them.

### Cross-repo changes

| Repo | Lines | What changes |
|---|---|---|
| celestiaorg/iavl | v0.19, v1 | Deferred persistence; collapse to the latest version |
| celestiaorg/cosmos-sdk | v0.46, v0.50, v0.51, v0.52, main | Store speedups, execution caches, signature pre-verification (v0.46), changeset recorder and applier |
| celestiaorg/celestia-core | v0.34, v0.42, main | Parallel commit verification, ed25519 cache and DeliverTx batch server (v0.34), `max_requesters`, `db_wal_fsync`, privval directory fsync, pebble tuning |
| celestiaorg/rsmt2d | main | Parity share arena |
| celestia-app children | v3.13.0 to v11.0.0 | Pin bumps and wiring only (for example [#8745](https://github.com/celestiaorg/celestia-app/pull/8745) for v3) |
| celestia-app parent | main | Multiplexer wiring, `tools/fastsync`, docker e2e, operator guide ([#8780](https://github.com/celestiaorg/celestia-app/pull/8780)) |

### Rollout

1. Every Ready change moves to a branch named `feature/fast-genesis-sync` in each repo, with a `-<line>` suffix where a repo has several lines (for example `-v0.46`). These branches are being created now. Where possible a feature branch points at an existing, tested integration commit, so current pins stay valid.
2. The celestia-app feature branch builds the multiplexer with every pin on a feature branch and passes the docker e2e test. Only then are the original PRs closed with a comment naming the branch and commit.
3. Maintainers merge the feature branches into their main and release branches separately.
4. Tag the iavl fork, the SDK lines and the celestia-core lines. Replace every pseudo-version pin in the children, the tools and the parent with those tags.
5. Release the patched children and point the `Makefile` `CELESTIA_V*_VERSION` entries at them. Until then a release embeds unpatched children, which ignore the new options.

Excluded from the feature branches: the `blocksync-events-off` option (it changes `/block_results`), the block sync pipeline (celestia-core [#3802](https://github.com/celestiaorg/celestia-core/pull/3802), [#3798](https://github.com/celestiaorg/celestia-core/pull/3798); no gain shown at the current era), celestia-core #3800, rsmt2d #473 and iavl [#4](https://github.com/celestiaorg/iavl/pull/4).

## Alternative Approaches

- **Literal `pebble.NoSync`.** Rejected. pebble buffers NoSync writes in user space, so a process kill loses them, and the DBs end up out of order. A test node failed to start after a kill.
- **Fsync only on graceful stop.** Not enough. It does not cover panics or SIGKILL, and the tx_index DB is never closed.
- **Dropping only redundant fsyncs.** The two indexer fsyncs are not needed for recovery, but the other four order writes across DBs. You cannot drop them and survive a power loss. The gain would be small.
- **State sync.** Already exists and is fast, but the node starts from a snapshot and has no history. It does not replace a sync from genesis. Deferred persistence also has a known limit after state sync (see open questions).
- **Trusting the bundle publisher.** Simpler, but every consumer would trust one party. Header verification and the signed manifest remove that trust.
- **Shipping every commit with the bundle.** A full forward check needs about 130 GB of commits. The hash chain from one trusted header gives the same app hash guarantee with only the headers.
- **A binary manager instead of the multiplexer.** Out of scope; the speedups work with the existing multiplexer.

## Consequences

### Positive

- Faster genesis sync in every era, without changing what any node computes.
- Operators can turn off each risky speedup with one option.
- The hybrid path gives a verified starting state from one trust root, and an optional full re-execution.
- Validators keep stock durability at the tip.

### Negative

- A large change surface: five SDK lines, three core lines, the iavl fork and nine children. Each needs tags and release work.
- More options for operators to understand. The operator guide (#8780) documents them.
- A power loss during catch-up with `db_wal_fsync = "catchup"` can leave a node that needs a rollback or a re-sync.
- Deferred persistence and `pruning = "everything"` remove app-state rollback and historical queries while syncing.
- In `"sync-only"` mode a v4 to v8 child serves no queries or transactions until the node passes v8.
- The sync-only cache is safe only while every entry point that reads through it stays refused. A missed entry point would fork that one node (a wrong app hash), not the network.

### Neutral

- The changeset bundle is about 102 GB, and someone has to host it.

## Open Questions

- **Hosting.** Where to publish the bundle is undecided and is a maintainer decision. [#8830](https://github.com/celestiaorg/celestia-app/pull/8830) compares the options and recommends R2 plus a torrent. For now the prototype bundle stays in a private bucket and is not public.
- **Speed table.** No mainnet replay with the final code has been measured. The operator guide's speed table stays empty until it is. Prototype numbers exist for single speedups only (for example about 21% more blocks per second in the v6 era with the inter-block cache).
- **Phase 2 mainnet test.** A full mainnet sync with the feature branches, recording on, and a real multiplexer v3 to v4 switch is still to be run.
- **State sync limit.** A node started from a state sync snapshot may stay in per-block mode when a store did not change in the snapshot's last block. iavl [#4](https://github.com/celestiaorg/iavl/pull/4) fixes it but needs a rebase onto #5. Genesis sync is not affected.
- **Genesis trust root.** Deriving the genesis validator set from the gentxs, so `fshdr` can verify from genesis without a trusting period, is not implemented.
- **Defaults.** `db_wal_fsync = "catchup"` was kept as the default. Whether `max_requesters` should change from 40 waits for the speed measurements.

## References

- Operator guide: [celestia-app#8780](https://github.com/celestiaorg/celestia-app/pull/8780)
- Docker e2e determinism test: [celestia-app#8792](https://github.com/celestiaorg/celestia-app/pull/8792)
- [ADR 022: Multi-Versioned State Machine](./adr-022-multi-versioned-state-machine.md)
- Issues: [celestia-app#8778](https://github.com/celestiaorg/celestia-app/issues/8778) (systemd `KillMode`), [celestia-app#8779](https://github.com/celestiaorg/celestia-app/issues/8779) (halt child), [celestia-core#3793](https://github.com/celestiaorg/celestia-core/issues/3793) (prune stall), [celestia-core#3794](https://github.com/celestiaorg/celestia-core/issues/3794) (pebble disk growth)
- `docs/ai/invariants.md`
