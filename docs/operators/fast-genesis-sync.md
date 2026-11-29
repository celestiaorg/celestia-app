# Fast genesis sync

This guide is for operators who sync a node from genesis (or from a bootstrapped state) with the multiplexer build of `celestia-appd`. Syncing replays every app version era through the embedded binaries, so the settings below matter much more than they do at the tip.

> **Status: draft.** Measured speeds are marked `TODO` and will be filled in from measurements before this guide is final.
>
> **Unreleased.** No released `celestia-appd` has the `config fast-genesis-sync` command, the `[performance]` speedup options, the new `[storage]` and `[blocksync]` settings, or the [hybrid path](#hybrid-path-verified-changesets). They exist only in builds from the `prototype/fast-genesis-sync` branches (celestia-app, celestia-core, cosmos-sdk) and can change before release. With a released build, apply the settings that build knows by hand (see [Set the values by hand](#set-the-values-by-hand)); a released build ignores the keys it does not define.

## Quick checklist

1. Before the first start, run `celestia-appd config fast-genesis-sync` (see [Recommended config](#recommended-config)), or set the same values by hand.
2. Run the node under systemd with `KillMode=mixed` (see [Run under systemd](#run-under-systemd)). The `db_wal_fsync` default, `"auto"`, picks the safe mode for a validator by itself (see [Storage settings while catching up](#storage-settings-while-catching-up)).
3. Decide how to handle block retention before the node reaches the v4 upgrade (see [Block retention](#block-retention)). The command turns retention off, so the node keeps every block it replays.
4. Once the node has caught up, the speedups turn themselves off (see [Catch-up only by default](#catch-up-only-by-default)). Restore the settings the command lists (pruning, snapshots, indexer, and retention as described in [Block retention](#block-retention)). If the network still runs v4 to v8, also set `inter-block-cache = "off"` and restart (see [Inter-block cache](#inter-block-cache)).

## Catch-up only by default

The speedups run while the node is catching up and turn off once it has caught up, so a node at the tip runs the stock code paths. Each binary decides per block, at the start of the block, and never changes its mind in the middle of one. Both paths compute the same results; only speed and write timing differ.

- **Parent (CometBFT and the v12 app).** Catching up means block sync is running (the consensus reactor's `WaitSync`). The multiplexer reads this once at the start of every `FinalizeBlock` and passes it to the v12 app and to DeliverTx batching. CometBFT turns parallel commit verification off before it switches to consensus. Blocks the node still catches up on after that switch, through the propagation reactor, run without the speedups.
- **Embedded children (v1 to v11).** They run without CometBFT and judge by block age: catching up starts when a block is more than 10 minutes old and, on v4 and later, ends once blocks are less than a minute old (on v1 to v3, at the first block younger than 10 minutes).
- Each binary logs every switch with its height (`speedups` in the children and the v12 app, `catch-up speedups` in the multiplexer).

| Speedup | While catching up | At the tip |
| --- | --- | --- |
| Parallel commit, execution caches, signature pre-verification | On | Off (`[performance] speedups = "catchup"`) |
| DeliverTx batching (v1 to v3) | On | Off (`[performance] speedups = "catchup"`, read by the parent) |
| Parallel commit verification | On | Off (`[blocksync] speedups = "catchup"`) |
| Deferred persistence | On | Off (already catch-up only) |
| Database WAL fsync skipping | On for a non-validator | Off (`db_wal_fsync = "auto"`) |
| Pebble tuning and shared cache | On | **On** (see below) |
| Async pruning (v4 and later) | On | **On** (see below) |
| ed25519 verification cache (v3 child only) | On | On while the v3 child runs; no off switch, and the v3 child never runs at the tip of a network on v4 or later |
| `max_requesters` | Block sync only | Not used |
| Sync-only inter-block cache (v4 to v8 children) | On while a v4 to v8 child runs | **Stays on, and no queries or transactions are served,** while a v4 to v8 child runs. Nothing changes once the node is past v8. If the network itself is on v4 to v8, set `inter-block-cache = "off"` and restart once caught up (see [Inter-block cache](#inter-block-cache)) |

`speedups = "always"` (in `[performance]` or `[blocksync]`) keeps them on at the tip, as earlier drafts did; `"off"` never runs them, and in `app.toml` also turns deferred persistence off. The per-feature keys (`parallel-commit`, `execution-caches`, `signature-preverify`, `delivertx-batch`, `parallel_commit_verify`) still turn a single speedup off.

Two speedups stay on at the tip because they are fixed when the node starts and are harmless or better there:

- **Pebble tuning and the shared cache** change only cache sizes, bloom filters, block and file sizes and compaction concurrency. The on-disk format is unchanged, nothing a node computes depends on them, and a larger cache also helps at the tip. Memory stays bounded by `pebble_memory_reserve_mb`.
- **Async pruning** only changes when pruning runs: the same versions are deleted by the same code, in the background instead of inside `Commit`. It never touches the latest version, the app hash or any state a block reads. A failed prune is logged and retried, as before.

## Recommended config

`celestia-appd config fast-genesis-sync` writes the recommended sync settings into `config/config.toml` and `config/app.toml`. It keeps comments and every other setting, adds a missing key with its documentation, backs up each file it changes and prints every change. Run it with `--dry-run` first to see the changes without writing them, and with `--home` for another home directory.

```sh
celestia-appd config fast-genesis-sync --dry-run
celestia-appd config fast-genesis-sync
```

It sets:

| File | Setting | Value |
| --- | --- | --- |
| `config.toml` | `[storage] db_wal_fsync` | `"auto"`; an explicit `"catchup"` written by older builds is replaced (and reported), an explicit `"always"` is kept |
| `config.toml` | `[blocksync] speedups` | `"catchup"` |
| `config.toml` | `parallel_commit_verify` (top level) | `true` |
| `config.toml` | `[blocksync] max_requesters` | `160` |
| `config.toml` | `[tx_index] indexer` | `"null"` |
| `app.toml` | `pruning`, `min-retain-blocks`, `iavl-disable-fastnode` (top level) | `"everything"`, `0`, `true` |
| `app.toml` | `[state-sync] snapshot-interval` | `0` |
| `app.toml` | `[performance] speedups`, `deferred-persistence` | `"catchup"`, `"sync"` |
| `app.toml` | `[performance] execution-caches`, `parallel-commit`, `async-pruning`, `signature-preverify`, `delivertx-batch` | `true` |
| `app.toml` | `[performance] inter-block-cache` | `"sync-only"` |

Read [Inter-block cache](#inter-block-cache) before you keep `"sync-only"`: the node serves no queries or transactions while a v4 to v8 child runs. `max_requesters = 160` holds up to 160 blocks in memory. The command does not touch `log_level`. Files whose settings are already in place are left as they are, without a backup.

### Set the values by hand

Use this with a build that has no `config fast-genesis-sync` command, or if you prefer to edit the files yourself. A freshly initialized home directory already has most keys with their documentation; an existing one keeps its old values, so check each one. Edit each key where it already is. Top-level keys go before the first `[section]` header: TOML puts any key written below a header into that section, where the node does not read it. Skip the keys your build does not define (see the status note at the top).

`config/config.toml`:

```toml
# Top level (before the first [section]):
log_level = "warn"
parallel_commit_verify = true

[blocksync]
speedups = "catchup"
max_requesters = 160

[tx_index]
indexer = "null"

[storage]
db_wal_fsync = "auto"   # keep an explicit "always"
```

`config/app.toml`:

```toml
# Top level (before the first [section]):
pruning = "everything"
min-retain-blocks = 0
# Skip building IAVL's fast-node index.
iavl-disable-fastnode = true

# No state sync snapshots while syncing. Snapshots are expensive and a node
# that is still catching up cannot usefully serve them.
[state-sync]
snapshot-interval = 0

[performance]
speedups = "catchup"
deferred-persistence = "sync"
execution-caches = true
parallel-commit = true
async-pruning = true
signature-preverify = true
delivertx-batch = true
inter-block-cache = "sync-only"   # read Inter-block cache first
```

Notes:

- `log_level = "warn"` removes per-block logging, which is a measurable cost at tens of blocks per second.
- A `null` indexer means transaction and block event queries (`/tx_search`, `/block_search`) return nothing for the synced range. Re-enable the indexer and reindex if you need those queries.
- With `snapshot-interval = 0` the node cannot serve state sync snapshots until you restore a non-zero value. Remember to restore it after catching up (see [After the node has caught up](#after-the-node-has-caught-up)).
- `iavl-disable-fastnode = true` only affects the speed of some reads. It does not change the app hash. Keep `iavl-disable-fastnode = true` after catching up: setting it back to `false` makes the node build the fast-node index for the whole state at the next start, which can take hours.

## Run under systemd

With the default `KillMode=control-group`, `systemctl stop` sends SIGTERM to the parent and the embedded child at once. The child exits while the parent is mid-block, the parent's `FinalizeBlock` fails and it panics before closing its databases (see [celestia-app#8778](https://github.com/celestiaorg/celestia-app/issues/8778)). `KillMode=mixed` sends SIGTERM to the parent only; the parent stops its node and then the child, and systemd kills anything still alive after `TimeoutStopSec`.

```ini
[Unit]
Description=Celestia node (genesis sync)
After=network-online.target
Wants=network-online.target

[Service]
User=celestia
ExecStart=/usr/local/bin/celestia-appd start --home /home/celestia/.celestia-app
Restart=on-failure
RestartSec=5
LimitNOFILE=65535

# Signal only the main process on stop; the parent stops the embedded child itself.
KillMode=mixed
# Give the parent time to stop CometBFT, stop the child and close its databases.
TimeoutStopSec=300

[Install]
WantedBy=multi-user.target
```

Use `Restart=on-failure` rather than `always` so that a deliberate stop or a `halt-height` is not restarted in a loop.

## Storage settings while catching up

These `config/config.toml` options are read by the parent's CometBFT, so they apply to every era. The embedded children also follow `db_wal_fsync` for the application DB. They change only how the node's databases are written, never what is computed. Both are pebbledb only.

### `[storage] db_wal_fsync`

```toml
[storage]
db_wal_fsync = "auto"   # default (empty also means auto)
```

- `"auto"` behaves as `"always"` on a validator and as `"catchup"` otherwise. The node counts as a validator when `priv_validator_laddr` is set (remote signer) or when its key is in the validator set. It checks at start and after every block it block syncs; once it finds it is a validator, it fsyncs every database WAL and keeps `"always"` until the process exits.
- `"catchup"` skips the fsync of the database write-ahead logs (WAL) only while block syncing. Every write still reaches the kernel before it returns, so a process crash (panic, SIGKILL, OOM kill, a `TimeoutStopSec` kill) loses nothing.
- `"always"` restores stock behaviour.
- A WAL that skipped a sync is fsynced when it is closed, and every open WAL is fsynced before the node switches to consensus. At the tip the node fsyncs as stock does.
- The embedded children (v1 to v11) apply the same setting to the application DB. Before it starts each child, the multiplexer resolves the mode and passes it in `CELESTIA_DB_WAL_FSYNC` (`always` or `catchup`). With `always` the child never skips. With `catchup`, or when the variable is missing, the child skips the WAL fsync while the block it executes is more than 10 minutes old; at the first younger block it fsyncs every WAL and stops skipping. After a chain halt longer than 10 minutes, the first block after the restart can still be written with its WAL fsync skipped; the next block makes it durable. The child keeps its own marker, `data/app_db_wal_fsync_skipped`, which the parent also checks at start.
- A key that joins the validator set while a child is running takes effect for the application DB when the next child starts (at the next upgrade); the running child keeps its block-age rule, which already fsyncs at the tip.
- Before `InitChain` the consensus validator set is empty (a Celestia genesis file sets the validators through gentxs), so CometBFT alone would resolve `always`. For a node with no saved state, the multiplexer then reads the genesis gentxs and exported staking validators: if the local consensus key is in neither, it passes `catchup` to the first child; if the key is there, the genesis cannot be parsed, or `priv_validator_laddr` is set, it passes `always`. While the node replays history it signs nothing: a key that joined the validator set later in the v1 to v3 history only signs at the tip, where the child's block-age rule already fsyncs every write. A restart resolves from the stored validator set, and later children get the running node's mode. Builds before `"auto"` wrote `db_wal_fsync = "catchup"` explicitly; `celestia-appd config fast-genesis-sync` replaces it with `"auto"`.
- It does not touch the consensus WAL (`cs.wal`) or `priv_validator_state.json`.
- Before the first skipped fsync the node writes `data/db_wal_fsync_skipped`, holding the OS boot ID. After a process crash (same boot) the node fsyncs the WALs, removes the marker and starts.
- After a power loss or kernel crash during catch-up (different boot), the databases may be out of order with each other and the node refuses to start. Recover with one of:
  1. `rollback`, which also clears the marker, then restart;
  2. re-sync from a state sync snapshot, keeping `priv_validator_state.json` (never delete or reset it);
  3. start once with `--accept_unsynced_db_crash` to try the handshake anyway.

With `"auto"` a validator does not take this risk, with one exception: if its key joins the validator set while an embedded child is running, that child's application DB keeps the block-age rule until the next child start. Restart the node after the key joins the set to close that window. Set `db_wal_fsync = "always"` if you cannot accept it on another node either. Sources: [celestia-core#3819](https://github.com/celestiaorg/celestia-core/pull/3819) (backport [celestia-core#3822](https://github.com/celestiaorg/celestia-core/pull/3822)).

### Pebble tuning and shared cache

```toml
[storage]
pebble_tuning = true              # default
pebble_cache_size_mb = 0          # 0 = automatic
pebble_memory_reserve_mb = 20480  # default
```

Pebble tuning stays on at the tip (see [Catch-up only by default](#catch-up-only-by-default)). With `pebble_tuning = true` every node database shares one block cache and gets bloom filters, larger blocks and files, and `clamp(CPUs / 4, 2, 8)` concurrent compactions. The on-disk format is unchanged; `false` restores the engine defaults (8 MiB cache per database). With `pebble_cache_size_mb = 0` the cache is sized from the machine:

```text
RAM   = min(MemTotal, smallest cgroup memory limit, v1 or v2)
cache = clamp((RAM - pebble_memory_reserve_mb) * 2/5, 256 MiB, 64 GiB)
```

For example 32 GiB gives 4.8 GiB, 64 GiB gives 17.6 GiB and 128 GiB gives 43 GiB. The reserve is left for the embedded app process, the node's heap and the OS; the app should stay within about the reserve minus 4 GiB. The node's worst case is about twice the cache plus 2.5 GiB, because the cache lives on the Go heap. Sources: [celestia-core#3821](https://github.com/celestiaorg/celestia-core/pull/3821) (backport [celestia-core#3824](https://github.com/celestiaorg/celestia-core/pull/3824)). It tunes the node's own databases, not the application DB.

## Block retention

The default `min-retain-blocks` is 9750 (`2 * SnapshotInterval`, see [`pkg/appconsts/initial_consts.go`](../../pkg/appconsts/initial_consts.go)). The first embedded child that returns a retain height is the v4 binary. At that point the parent prunes every block below the retain height synchronously inside block processing. After a long sync that is millions of blocks and the node stalls for hours (see [celestia-core#3793](https://github.com/celestiaorg/celestia-core/issues/3793)).

Pick one:

- **Retention off.** Set `min-retain-blocks = 0` in `config/app.toml` (the command does this). The node then keeps every block it replays, and nothing is pruned during the sync. This only defers the cost: if you later restore a non-zero value, every block below the new retain height becomes prunable at once, and the parent prunes that whole backlog synchronously, so the node stalls for hours just as described above. Either keep retention off for good (the node keeps the full block history and needs the disk for it), or restore it once at a time when a long stall is acceptable, for example before the node serves anything, and let it finish.
- **Start from an empty blockstore.** Bootstrap CometBFT at the height `H` of an application DB you already have (for example one built by the [hybrid path](#hybrid-path-verified-changesets)), instead of replaying history. The CometBFT state store and block store must be empty. Use either:
  - the stock command, `celestia-appd comet bootstrap-state --height H`. It verifies `H` with a light client configured in `config.toml` `[statesync]` (`rpc_servers`, `trust_height`, `trust_hash`, `trust_period`), so the trust root must be inside the trusting period;
  - `fsboot bootstrap` from `tools/fastsync` ([celestia-app#8808](https://github.com/celestiaorg/celestia-app/pull/8808), draft). It writes the same bytes as the stock command, checked against a verified header `H+1` from `fshdr`, so it needs no light client or trusting period. It requires at least two distinct `-rpc` servers that return identical values, unless you pass `-allow-single-source` or read from a node you run with `-src-data`.

  ```sh
  fsboot bootstrap -home ~/.celestia-app -height H -expected expected.tsv \
    -rpc https://rpc-a.example,https://rpc-b.example
  ```

  No header authenticates validator proposer priorities or the consensus params other than block max bytes and max gas. Both commands take them from their source, so a single source is trusted for them.

Note that the start hook only raises a non-zero `min-retain-blocks` to the minimum; `0` is left alone.

## Deferred persistence across upgrades

No restart is needed at any upgrade. Each binary that executes blocks decides at commit time whether to defer writes, and a DB left in deferred state by one binary is picked up by the next:

- The v3 child turns deferred persistence on at the first block of a sync from genesis.
- At the v4 upgrade the trees are still in the IAVL v0.19 format. The v4 child executes one block with per-block writes, then deletes the versions below the latest (log line `deferred persistence: deleted the versions below the latest to turn the mode on`) and turns the mode on.
- Every later binary loads the DB with the mode already on (`deferred IAVL persistence on`).
- At the tip the node logs `deferred IAVL persistence off: caught up` and writes every block.

If the mode stays off, the binary logs the reason once at `info` level (`deferred IAVL persistence stays off while catching up`). With `log_level = "warn"` that line is hidden; use `log_level = "info"` for the first minutes after an upgrade if you want to confirm the mode.

## Inter-block cache

The multiplexer starts the v4 to v8 children with the inter-block cache disabled because of races with concurrent queries ([celestia-app#7750](https://github.com/celestiaorg/celestia-app/pull/7750)): a concurrent read can leave a stale value in the cache and fork the node. The v3 child runs with the cache forced on, because its upgrade-height commit depends on it ([celestia-app#7770](https://github.com/celestiaorg/celestia-app/issues/7770)), and v9 and later keep it on. A patched v4 to v8 child can turn the cache on in a mode that serves nothing else ([celestia-app#8809](https://github.com/celestiaorg/celestia-app/pull/8809), draft):

```toml
[performance]
inter-block-cache = "sync-only"    # default "off"
inter-block-cache-size = 100000    # entries per store, read only in "sync-only" mode
```

- While a v4 to v8 child runs in this mode it refuses CheckTx, ABCI queries (except peer filtering), every gRPC and REST request, Simulate and state sync. The node cannot accept transactions or answer queries until it is past v8. Block execution and `Info` are unchanged.
- This mode does not turn off at the tip. If the network's live version is v4 to v8, catching up does not bring these services back: set `inter-block-cache = "off"` and restart the node once it has caught up.
- Only patched v4 to v8 children read the key; v3, v9 and later, and unpatched children ignore it. The parent validates both keys at startup.
- `"off"` leaves the current behaviour unchanged. This key is distinct from the SDK's top-level `inter-block-cache` bool, which the multiplexer keeps forcing to `false` for v4 to v8.
- Results, events, gas and the app hash do not change. A prototype measured about 21% more blocks per second in the v6 era.

## Sync speedups

The sync speedups are on by default while the node catches up and off at the tip (see [Catch-up only by default](#catch-up-only-by-default)). The ones that carry risk have a config option to turn them off. None of them changes the app hash, events or gas; they only change how fast blocks are verified, executed and written. The option names below are taken from the open pull requests and can still change before release.

### Which eras get which speedup

The parent `celestia-appd` runs CometBFT for every height, so the `config.toml` options apply to every era. The `app.toml` options are read by the binary that executes the block: the embedded child for v1 to v11, the parent from v12. The embedded children share the parent's home directory and read the same `config/app.toml`; a child ignores keys it does not know. Pass these options in `app.toml`, not as command-line flags: the parent rejects flags it does not define, and it does not define the child-only ones.

Once every embedded child is patched, the eras get:

| App version era | Binary (cosmos-sdk line) | `app.toml` `[performance]` options |
| --- | --- | --- |
| v1 to v3 | v3 child (v0.46) | `signature-preverify`, `parallel-commit`, `execution-caches`, `deferred-persistence`, `deferred-flush-interval`; `delivertx-batch` (read by the parent) |
| v4, v5 | v4 and v5 children (v0.50) | `parallel-commit`, `async-pruning`, `execution-caches`, `deferred-persistence`, `deferred-flush-interval` |
| v6 | v6 child (v0.51) | `parallel-commit`, `async-pruning`, `execution-caches`, `deferred-persistence`, `deferred-flush-interval` |
| v7 to v11 | v7 to v11 children (v0.52) | `parallel-commit`, `async-pruning`, `execution-caches`, `deferred-persistence`, `deferred-flush-interval` |
| v12 and later | parent (main) | `parallel-commit`, `async-pruning`, `execution-caches`, `deferred-persistence`, `deferred-flush-interval` |

An era only gets a speedup if the child embedded in your release is patched. An unpatched child ignores these keys. Patched builds of every embedded child (v3.13.0, v4.1.0, v5.0.12, v6.4.10, v7.0.3, v8.0.8, v9.0.8, v10.5.0 and v11.0.0) exist on unmerged branches and pass the multi-version determinism test ([celestia-app#8792](https://github.com/celestiaorg/celestia-app/pull/8792)). Check the release notes of the release you run.

The patched children are on these celestia-app branches; the parent with every speedup is `claude/awesome-brahmagupta-sip7sa-parent-all`:

| Embedded version | Branch |
| --- | --- |
| v3.13.0 | `claude/awesome-brahmagupta-sip7sa-child-v3.13.0` |
| v4.1.0 | `claude/awesome-brahmagupta-sip7sa-child-v4.1.0` |
| v5.0.12 | `claude/awesome-brahmagupta-sip7sa-child-v5.0.12` |
| v6.4.10 | `claude/awesome-brahmagupta-sip7sa-child-v6.4.10` |
| v7.0.3-mocha | `claude/awesome-brahmagupta-sip7sa-child-v7.0.3-mocha` |
| v8.0.8 | `claude/awesome-brahmagupta-sip7sa-child-v8.0.8` |
| v9.0.8 | `claude/awesome-brahmagupta-sip7sa-child-v9.0.8` |
| v10.5.0 | `claude/awesome-brahmagupta-sip7sa-child-v10.5.0` |
| v11.0.0 | `claude/awesome-brahmagupta-sip7sa-child-v11.0.0` |

The multiplexer embeds release binaries by tag (`CELESTIA_V*_VERSION` in the `Makefile`). Before a release can embed a patched child, its pseudo-version dependencies must be replaced by tagged releases, the child must be tagged and released, and the `Makefile` must point to that tag. Until then a release embeds the unpatched children above.

### `config/config.toml`

| Option | Default | What it does | When to disable |
| --- | --- | --- | --- |
| `parallel_commit_verify` (top level) | `true` | Verifies the signatures of large commits on several cores while block syncing. Results are identical to sequential verification. | If it causes CPU contention with other processes on the host. |
| `[blocksync] speedups` | `"catchup"` | When `parallel_commit_verify` applies: `"catchup"` until the switch to consensus, `"always"`, or `"off"`. | Set `"off"` to run stock verification everywhere. |
| `[blocksync] max_requesters` | `40` | Number of blocks requested ahead of the one being applied, in `[2, 1000]`; `0` means the default. Worst-case memory is `max_requesters` times the maximum block size. | Lower it on hosts with little memory. Raising it helps only when peers are slow. A prototype measured a gain with `160` between heights 3.5M and 4.7M; whether the default changes is decided by the speed measurements. |

### `config/app.toml`

All keys are in the `[performance]` section. A missing key means its default, so an `app.toml` written by an older release gets the speedups without editing.

`speedups` (default `"catchup"`) decides when `parallel-commit`, `execution-caches`, `signature-preverify` and `delivertx-batch` run: only while catching up, `"always"`, or `"off"`. The keys below turn each one off.

| Option | Default | What it does | When to disable |
| --- | --- | --- | --- |
| `signature-preverify` | `true` | Verifies a block's secp256k1 signatures in parallel before executing it and caches the valid ones. v1 to v3 only. | If it causes CPU contention. |
| `delivertx-batch` | `true` | The parent sends all transactions of a v1 to v3 block to the child in one call instead of one call per transaction. Used only when the child supports it; blocks over 64 MiB use per-transaction calls. Not written to a new `app.toml`; add the key to turn it off. | If the parent and the v3 child fail to communicate. |
| `parallel-commit` | `true` | Writes, hashes and commits the stores in parallel. | If you suspect a store write problem. |
| `async-pruning` | `true` | Prunes old IAVL versions in the background instead of inside `Commit`. v4 and later only. Not gated by `speedups`: it stays on at the tip. | If pruning falls behind or disk use grows. |
| `execution-caches` | `true` | Caches decoded params and validators (and, on v1 to v3, bech32 addresses) during block execution. Gas and results are unchanged because the store is still read. | If you suspect stale cached data. |
| `deferred-persistence` | `"sync"` | `"sync"` keeps new IAVL nodes in memory while the node is catching up and writes them every `deferred-flush-interval` blocks; at the tip it flushes and goes back to writing every block. `"off"` writes every block. See [Deferred persistence](#deferred-persistence). | If you need app-state rollback, or the host has little memory. |
| `deferred-flush-interval` | `100` | Blocks between flushes in deferred mode. After a crash the node replays at most this many blocks. | Lower it to bound memory and replay after a crash. |

`blocksync-events-off` is not part of the default set. It exists only on unmerged branches, defaults to `false` and changes what `/block_results` returns for synced blocks, so leave it unset.

### Deferred persistence

`"sync"` turns on only when both of these hold:

- The node is catching up: the block time is more than 10 minutes behind the wall clock. The wall clock only decides when data is written, never what is computed.
- The node keeps no history that deferred mode would delete. On v4 and later, with `pruning = "everything"`, the node deletes the few versions stock pruning still holds and turns the mode on; a larger history (for example right after switching from `"default"`) is left to stock pruning first, so the mode turns on once that has caught up. With any other pruning setting the mode turns on only when every tree holds at most one version below the latest. On v1 to v3, pruning must not keep more recent versions than `deferred-flush-interval`, state sync snapshots must be off (`snapshot-interval = 0`) and IAVL lazy loading must be off.

The default `pruning = "default"` keeps history, so with it deferred persistence stays off. For a fast sync from genesis set:

```toml
pruning = "everything"
```

With `pruning = "everything"` the node keeps no historical state, so queries at past heights fail. Restore your usual pruning after the node has caught up.

Things to know before you rely on it:

- **Rollback.** A DB written in deferred mode holds only the last flushed version, so its app state cannot be rolled back. Only CometBFT state can be rolled back, to a height at or above the last flushed version; the node then replays the blocks after the last flushed version on start. On v4 and later `rollback` does this by itself and refuses a lower target. On v1 to v3 `rollback` refuses and asks for `rollback --cometbft-only`. If you need app-state rollback, run with `deferred-persistence = "off"`.
- **Crashes.** A kill between flushes loses nothing that cannot be recomputed: on the next start the node repairs the store and CometBFT replays up to `deferred-flush-interval` blocks.
- **Shutdown.** On SIGINT or SIGTERM the store flushes before it exits. The default interval of 100 is small enough for that flush to finish before the multiplexer kills the child.
- **State sync.** A node started from a state sync snapshot may stay in per-block mode: activation can refuse when a store did not change in the snapshot's last block. A fix exists on an unmerged branch ([celestiaorg/iavl#4](https://github.com/celestiaorg/iavl/pull/4)). Syncing from genesis is not affected.
- **Memory.** Up to `deferred-flush-interval` blocks of new IAVL nodes stay in memory. On v4 and later about 4 million unflushed nodes (1 to 2 GB) force an earlier flush.

Every line accepts the same values, so the shared `app.toml` works for all eras. Any other value stops the binary that reads it:

- `deferred-persistence`: `"sync"`, `"off"` or `"always"`. `"always"` defers at the tip too and prunes the DB to one version on start (v4 and later). The v1 to v3 child has no such mode: it runs `"always"` as `"sync"` and logs that at start.
- `deferred-flush-interval`: `0` means the default (100). Any positive value is accepted. The v1 to v3 child runs values above 1000 as 1000 (it logs that at start), because it bounds memory only by the interval.

## Expected speeds

TODO: fill this table from measurements. Do not estimate. Record the hardware, disk type, config used and the date alongside the numbers.

| App version era | Height range | Blocks per second | Notes |
| --- | --- | --- | --- |
| v1 to v3 | TODO | TODO | TODO |
| v4 | TODO | TODO | TODO |
| v5 | TODO | TODO | TODO |
| v6 | TODO | TODO | TODO |
| v7 to v11 | TODO | TODO | TODO |
| v12 and later (native) | TODO | TODO | TODO |

Hardware used for the measurements: TODO.

## Hybrid path (verified changesets)

Instead of executing every block, the hybrid writes recorded store changes into the application DB, checks the app hash at every height against verified headers, and bootstraps CometBFT at the target height. Block sync then continues with full execution. All parts are draft pull requests and experimental: run them on machines you can rebuild and keep the `expected.tsv` and logs of every run.

1. **Get the changeset bundle.** Bundles are recorded by a full node syncing from genesis with `CELESTIA_CHANGESET_OUT=<dir>` set in its environment; the embedded children inherit it, so one run records every era. `CELESTIA_CHANGESET_BLOCKS_PER_FILE` sets the file size (default 10000 blocks). Recording does not change the app hash. A bundle of per-block changeset files with a signed `manifest.json`. `manifest verify` checks the ed25519 signature before parsing, then every file's size and sha256 ([celestia-app#8828](https://github.com/celestiaorg/celestia-app/pull/8828), [#8829](https://github.com/celestiaorg/celestia-app/pull/8829)). Where the bundle is hosted is a maintainer decision ([#8830](https://github.com/celestiaorg/celestia-app/pull/8830)).
2. **Verify headers.** `fshdr verify` anchors one header (a light-client trust root inside the trusting period, or a header hash you supply) and checks the hash chain down to height 1. `fshdr forward` checks up from a trusted header, including commits and validator sets. Both write `expected.tsv`: the trusted app hash after each height ([#8805](https://github.com/celestiaorg/celestia-app/pull/8805) to [#8807](https://github.com/celestiaorg/celestia-app/pull/8807)).
3. **Apply.** The appliers write the changesets and compare the app hash after every height with `expected.tsv`; a mismatch stops the run. There is one applier per store line: SDK v0.46 for app v1 to v3 ([cosmos-sdk#218](https://github.com/celestiaorg/cosmos-sdk/pull/218), [#301](https://github.com/celestiaorg/cosmos-sdk/pull/301), [#231](https://github.com/celestiaorg/cosmos-sdk/pull/231), [#232](https://github.com/celestiaorg/cosmos-sdk/pull/232), [#302](https://github.com/celestiaorg/cosmos-sdk/pull/302), [#233](https://github.com/celestiaorg/cosmos-sdk/pull/233)) and SDK v0.50 and later for app v4 and later ([cosmos-sdk#283](https://github.com/celestiaorg/cosmos-sdk/pull/283) to [#300](https://github.com/celestiaorg/cosmos-sdk/pull/300)). The `tools/fastsync` commands `cstool46` and `cstool50` run them ([celestia-app#8833](https://github.com/celestiaorg/celestia-app/pull/8833), [#8834](https://github.com/celestiaorg/celestia-app/pull/8834)). Before applying anything, each checks that the DB's latest commit matches `expected.tsv`. Exit code 1 is an ordinary error that leaves the DB at its last verified height, 2 is an app hash mismatch and 3 is a panic. `fastsync.sh` marks the DB as poisoned on any exit code other than 0 or 1; rebuild that home instead of reusing it.
4. **Bootstrap.** `fsboot bootstrap` at the target height (see [Block retention](#block-retention)). `scripts/fastsync.sh` runs steps 2 to 4 end to end ([#8811](https://github.com/celestiaorg/celestia-app/pull/8811)).
5. **Re-execute segments (optional).** For full verification, save checkpoint homes while applying and run a stock node over each segment `[c_k, c_k+1]` with `scripts/segment.sh`. Segments are independent and can run on separate machines ([#8831](https://github.com/celestiaorg/celestia-app/pull/8831) orchestrates this).

Trust model:

- You trust one root: a light-client trust height and hash (the same weak-subjectivity input as state sync), or one header hash obtained out of band from sources you trust. A trust root at genesis (the genesis validator set) is not implemented.
- You trust the binaries you built.
- RPC servers, block stores, changeset files, the bundle host and checkpoint buckets are untrusted; every value taken from them is checked.
- The appliers are strict by default: a height is applied only once a trusted header app hash for it is known. A recorded hash alone is not enough.
- After step 4 the application state has the committed app hash at every height, but the transitions were not executed locally. Execution bugs shared by +2/3 of validators would not be caught.
- Step 5 executes every transition with stock code and checks each segment's boundary headers against the verified ones.
- Proposer priorities and consensus params other than block max bytes and max gas are not in any header hash; `fsboot` trusts its source for them, as the stock command does.

## Disk space

A sync without retention keeps every block. Disk use during the sync can exceed the size of the data because of database compaction behaviour; this is being investigated in [celestia-core#3794](https://github.com/celestiaorg/celestia-core/issues/3794). Leave generous free disk headroom and watch usage during the sync.

## Halting at a height

If you set `halt-height`, the node exits with a consensus failure when it reaches that height. This is expected. Earlier releases could leave the embedded child running after that exit; see [celestia-app#8779](https://github.com/celestiaorg/celestia-app/issues/8779). If a `celestia-appd` process is still running after the node exited, stop it before you start the node again.

## After the node has caught up

Once the node is at the tip the speedups turn off by themselves, and with `db_wal_fsync = "auto"` a validator already fsyncs every write. Then:

1. Restore `pruning` if you need historical state.
2. Restore `snapshot-interval` and `snapshot-keep-recent` if you serve state sync snapshots.
3. Decide about `min-retain-blocks` if you turned retention off. Restoring a non-zero value prunes every replayed block below the retain height in one synchronous pass, which stalls the node for hours (see [Block retention](#block-retention)). Keep it at `0` if you want the full block history, or restore it when a long stall is acceptable.
4. Re-enable the indexer if you need transaction or block event queries.
5. Set `[performance] inter-block-cache = "off"` and restart if you set `"sync-only"` and the network's live version is v4 to v8. Until then the node serves no queries or transactions.
6. Restore `log_level` to your usual value.
