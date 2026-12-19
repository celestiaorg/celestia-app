# fibre-readiness

A one-shot check, run by hand on the host that will run Fibre: can this host carry your stake's share of the Fibre target load (2.2 GiB/s network-wide)? It prints result, target and OK or NOT OK for each check, and writes `readiness-report.json`.

## Before you run it

- Do not run it on a host where a validator is signing or a Fibre server is already serving: it takes all CPU and disk for about a minute, plus setup and cleanup. Stop the node or use a maintenance window.
- Linux only, as the user that runs Fibre. The store backend is read from `config/server_config.toml` in the Fibre home: `--home <dir>`, else `$FIBRE_HOME`, else `~/.celestia-fibre`. Without that file the run stops with an error.
- Free disk, local backend only: about a minute of your ingress, 9 GiB at the smallest stake and more above about 1.2%. With less, the store check is skipped and the result is NOT OK.

## Run

Download `fibre-readiness_Linux_x86_64.tar.gz` or `fibre-readiness_Linux_arm64.tar.gz`, for this host's architecture, from the [celestia-app releases page](https://github.com/celestiaorg/celestia-app/releases) and unpack it. Or build it from a full clone (not a linked worktree), so that the report names the commit: `make build-fibre-readiness STATIC=true` (Go and a C compiler, on the target architecture), or `make build-fibre-readiness-docker` (Docker with buildx), both giving the static Linux binary `build/fibre-readiness`.

Then, from the directory that holds the binary:

```sh
./fibre-readiness --stake 1.02%
```

`--stake` is your validator's share of the total active voting power, with the `%` sign. To compute it from your consensus node's RPC, before you stop the node:

```sh
RPC=http://localhost:26657
ADDR=$(curl -s "$RPC/status" | jq -r .result.validator_info.address)
curl -s "$RPC/validators?per_page=100" | jq -r --arg a "$ADDR" '.result.validators
  | (map(.voting_power | tonumber) | add) as $t | .[] | select(.address == $a) | "\(.voting_power | tonumber * 100 / $t)%"'
```

Exit status: 0 OK, 2 NOT OK, 1 error. A bad flag or a missing config writes no report; a later error writes it with an `error` field and whatever was measured, and a check it did not finish has `no_verdict` set or is absent. A run first removes the report in the current directory: keep a copy of one you still need.

Email `readiness-report.json` to <fibre-readiness@celestia.org>.

## Output

```text
Stake 1.02%  ->  148/4096 rows
WARNING: this puts full Fibre load on this host for about 1 min.
Thresholds mainnet-v12-0 (PROVISIONAL, formulas only)

Store: local, in /home/fibre/.celestia-fibre/shards/readiness-bench-123
Preparing 75 blocks of signed PayForFibre transactions...

Store (local)                              result 124 MiB/s    target 124 MiB/s    OK
    reads 247 MiB/s of 247 MiB/s; for a 50/50 mix by bytes of large and small blobs
Disk capacity                              result 3.6 TiB      target 1.7 TiB      OK
PFF app processing under local Fibre load  result 0.31 s       target 0.40 s       OK
RESULT: OK
Written to ./readiness-report.json
```

| Line | What it measures | If NOT OK |
|---|---|---|
| `Store` | 60 s of uploads at your ingress rate and downloads at twice that, through a real Fibre server on the configured store; half the bytes in 128 MiB blobs, half in 3.6 MiB blobs. Result and target are write throughput; the line under it gives reads and, on NOT OK, the first error; the counts are in the report. Needs 98% of the target on writes and on reads; an upload has 2 s. A run that can no longer pass is stopped early. | Local: a faster disk or more CPU. S3: the bucket's request rate or the path to it. |
| `Disk capacity` | Free space on the filesystem of `<home>/shards` against 4 hours of ingress and, where the filesystem has a fixed number of inodes (ext4), free inodes against the shard files of those 4 hours. Local backend only. | A larger disk, or one with more inodes. |
| `Network download from reference node`, `Network upload to reference node` | Only with `--network`: 20 s each way to our reference node, receiving at your ingress rate and sending at twice that. Needs 98% of each target. Runs first, on its own. | More bandwidth, or a better route. |
| `PFF app processing under local Fibre load` | p95 of PrepareProposal through Commit of blocks of 500 Fibre payments, one every 0.8 s during the store run. Needs 0.40 s or less and at least 95% of the blocks completed in time. Not measured if the store run stopped early. | More or faster cores, or run consensus on another host. |

## What OK means

RESULT is OK when every line is OK. The load is paced at the target, so OK shows that this host meets the target, not how much spare capacity it has. It holds for the tested blob mix only: half the bytes in 128 MiB blobs, half in 3.6 MiB ones.

The load runs over loopback with a throwaway signer, a made-up chain and no storage budget limit, and blocks run against an in-memory app database. It never talks to your signer or app node, and sends nothing to us: the only traffic is to your own bucket (S3 backend) and random bytes to and from the reference node (`--network`).

The combined result assumes consensus and Fibre run on the same host. If consensus runs on another host, the store and disk lines stand, but the PFF line measured this host, not the validator's: say so when you send the report.

## Good to know

- `--network <url>` adds the network check. The plain `http://host:port` URL comes from us. It needs direct outbound IPv4, no proxy, and moves the amount of data it prints. If the node is busy or unreachable the run stops with an error before the store check: wait a few minutes, or run without it. It measures the path to one node, not whether your Fibre port is reachable.
- Local backend: it first moves a new empty file from `<home>/staging` to `<home>/shards`, as every Fibre upload does, creating both directories as the Fibre server would. If that fails, typically because only `shards/` is a separate mount, it stops with a configuration error: Fibre uploads would fail on this host.
- It leaves only `readiness-report.json` in the current directory. The load is written to `<home>/shards/readiness-bench-*`, or on S3 under the prefix printed as `Store: S3, bucket ... under ...`. It is removed on exit, also after one Ctrl-C; if that fails, the run ends in an error naming what is left. A killed run (`kill -9`, a second Ctrl-C, `Killed` for memory) leaves it behind: delete that directory, and treat the run as NOT OK. On S3 delete only the prefix that run printed, never all of `<prefix>/readiness-bench/` while another run may be active.
- S3: on exit the run lists its prefix and deletes everything under it, also PUTs that were cancelled but still landed. The credentials need permission to list the bucket (`s3:ListBucket`) and to delete. You pay for about 20,000 PUTs and 40,000 GETs at one shard per object, the deletes, and data transfer. On a versioned bucket the deleted objects stay as noncurrent versions until a lifecycle rule expires them.
- The thresholds are PROVISIONAL: formulas, not yet measured values. An OK may still change. A store on tmpfs or on deduplicating storage gives meaningless results: every upload carries the same bytes. TLS is not exercised.

For maintainers: `fibre-readiness --serve :8080`, with no other flag, runs the reference node on any OS. It serves one client IP at a time, for 90 s with a 150 GiB budget, IPv4 only, and the same IP again 2 minutes later. Expose it directly, not behind a proxy or load balancer: it tells clients apart by source IP.
