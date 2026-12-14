# ADR 033: Fibre storage delegation behind a validator gateway

## Changelog

- 2026-11-03: Initial delegate-key design, now recorded under Alternatives.
- 2026-11-30: Narrow delegation to storage and serving behind a validator gateway.
- 2026-12-01: Define how the gateway admits uploads and moves stored shards, and clarify what the validator still trusts the operator to do.

## Status

Proposed

## Context

- A validator may outsource disk capacity and shard serving while retaining control of its endorsements.
- Clients reach a validator-controlled gateway. The storage operator may lose, alter, or withhold data.
- The operator must have no network access to the validator's signer or app node.
- Independent operator signing and multiple active servers per validator are outside scope.

## Decision

The validator runs the public Fibre gateway and signs payment promises. One
private backend verifies, stores, and serves the validator's assigned shards.
Clients use the gateway for both uploads and downloads. The bonded validator
registers the gateway host with `MsgSetFibreProviderInfo`, using its validator
operator address as `Signer`. The registry keys the host by consensus address.
Delegation requires no new SDK message, genesis migration, or activation height.
[`SetFibreProviderInfo`][registry]

The validator controls the gateway's TLS key, its app node, and access to the
signer. The Fibre signer adapter rejects `SignVote` and `SignProposal` on the
client side. Its raw-signing method accepts a caller-supplied domain and
payload for the configured chain. Keep both the adapter and its upstream
endpoint unreachable from the operator. [`GRPCClient.SignRawBytes`, `SignVote`, and `SignProposal`][signer]

## Detailed design

### Identity and readiness

Configure a delegated-mode flag, backend address, private-call timeout (8 s by default), chain ID, and validator consensus public key.
The gateway checks the chain against its app node and the key against its signer. Private RPCs use mutual TLS with a validator-managed CA.
Each peer generates its key, checks its own role-specific certificate against configuration, and verifies the peer's role, chain, validator, and pinned key on every connection.
A session generation identifies one activation of the authorized backend. Admit calls only for that generation. A mismatch closes admission.
Rotate a peer key by fencing its generation and closing established connections.

The gateway owns public TLS, app and module health, `checkSigner`, `checkValidator`, and `checkRegistration`.
It uses the verified key in `healthDeps.pubKey` and drops `checkStore`.
The backend runs `checkStore` and omits the gateway's health dependencies. It skips signer creation and closure,
`tlsid.BuildServerCert`, and endorsement signing. Its configured consensus key supplies the object namespace,
assignment identity, and budget identity. [Startup][startup], [health dependencies][deps], [checks][health], [assignment][assignment], [budget][budget]

Enable server-wide `ForceTLS` on the public gateway. Client defaults stay the
same. For authenticated uploads and downloads, one `ClientConfig.ForceTLS`
setting makes the default dialer require TLS and verify the expected chain ID
and consensus key. A custom `NewClientFn` ignores the flag and must enforce
those checks itself on every dial. Pooled public connections can span private
cutovers. [`Server.Start`][startup], [`ClientConfig.ForceTLS`][client-config],
[`NewClient`][dial], [`DefaultNewClientFn`][default-dial], [`VerifyConnection`][tls-check]

### Private RPC and admission

The gateway sends the public upload request, `ExpiresAt` and `ShardRetention` from `VerifyPromise`, and the validator set at the promise height in a private `StoreShard` request.
An empty OK response acknowledges only the outstanding call. The gateway retains the typed promise and dispatch generation.
The backend supplies neither signing bytes nor a domain. Private `DownloadShard` reuses the public request and response types.

Only the gateway queries the validator's app node. The default [app client configuration][app-config] uses [plaintext gRPC][app-creds].
A chain ID cannot authenticate that endpoint, and giving the operator network access would expose the app query service to denial of service.
At session setup and each budget refresh the gateway supplies the head validator set and `FullStakeStorageBudget` over the authenticated channel.

Both listeners enforce `MaxMessageSize` on send and receive, `MaxConcurrentStreams` per connection, independent `MaxRequestMemory` budgets before reading bodies, and bounded admission waits.
Size each process for its buffered shards and decoding overhead. The backend owns `UploadVerifyWorkers` and the occupancy limiter.
Propagate cancellation and preserve gRPC status and details, including storage `ResourceExhausted` with `RetryInfo` and download `NotFound`.
[Server limits][limits], [ADR 029][occupancy-adr], [ADR 031][memory-adr]

### Upload

Reject `UnlimitedBudget` at delegated startup as a configuration error because it sets the budget to zero and disables the limiter.
A non-positive `FullStakeStorageBudget` already fails startup. Seed occupancy from the store and reject all uploads until the first positive stake-derived budget.
Keep the last derived budget after the validator leaves the head set. [Startup][seed], [occupancy][occ], [budget derivation][budget]

1. At the gateway run [`parsePromise`][parse] (chain ID, blob version, and `MinUploadSize`), reject a missing shard, and run [`checkShard`][shape] before signature verification.
   Run [`verifyPromise`][verify], including user signature and stateful validation, even for duplicates. Before forwarding, run [`verifyAssignment`][assignment] with one `GetByHeight` and `shardMap.Verify` on the submitted row indices.
2. Use one validator-controlled app process with [`fibre-promise-cache`][cache-config] enabled for every [`VerifyPromise`][app-query], including retries.
   Never load-balance or automatically fail over reservation queries. [Validation][reserve] reserves escrow locally by promise hash.
   App restart or deliberate replacement loses outstanding reservations and can admit competing promises against the same balance. Backend cutover preserves the app process. [ADR 025][restart]
3. The backend repeats parsing and user signature verification, using the gateway's stateful validation result even for a duplicate.
   For a new shard, check assignment against the supplied set, run `verifyShard` against the commitment, reserve capacity, and persist the shard and promise until the later of expiry and creation time plus retention.
   Return OK after storage succeeds or the duplicate existence check passes. [Upload path][upload]
4. While the request is live and its generation active, sign the retained promise's stripped payload with its existing domain.
   Apply the fence below before releasing the public reply. [`SignPaymentPromiseValidator`][promise]

### Download

At the gateway unmarshal the blob ID and reject an unsupported version before
forwarding. The backend performs the existing commitment lookup. Relay one
buffered unary response subject to the message cap and download reservation
on both hops. A download already dispatched may finish during a planned drain.
Starting the fence stops new dispatches to the old peer. [`Server.DownloadShard`][download]

### Operator cutover and recovery

To migrate from colocation, close public admission and drain the colocated server before transferring its store under the rules below.
Enable delegated mode and open the gateway at the registered host after verification. To roll back, fence the backend,
restore verified custody to the colocated server, disable delegated mode, and reopen there.
Pebble checkpointing for handoff and pausing pruning independently of the [server lifecycle][prune] require new work.

1. **Close admission.** Under the same lock used to admit signing calls, stop
   dispatch, invalidate the old generation, and close signing admission.
   Count each admitted call until it finishes. Under that lock, recheck
   generation and request liveness after signing before releasing the reply
   to the public handler. Discard a stale result. A late acknowledgment cannot
   enter the signer. An already admitted call may create a signature that the
   gateway discards. Drain admitted calls before declaring the fence complete.
   The gRPC signer uses its own five-second timeout and takes no caller
   context. Replies released before closure may already be in transit.
   [`GRPCClient.SignRawBytes`][signer], [`signTimeout`][sign-timeout]
2. **Stop storage mutations.** For a planned handoff drain backend writes,
   flush pending packs, and stop pruning before taking the checkpoint. Close
   old sessions, remove the old peer pin, and revoke the old backend's write
   **and delete** access before starting its replacement. The validator controls the bucket and its credentials and issues scoped credentials to the operator. Revoke them at the fence. In an emergency
   close admission and revoke access immediately, then recover from a trusted
   consistent copy. [`packedBackend.Close`][flush]
3. **Transfer the entire Pebble checkpoint and its payloads.** The checkpoint
   includes promises, prune indexes, shard markers, pack membership, and the
   saved object namespace. Copy every referenced local shard file. For single
   objects retain or copy each object at its key. For packed shards retain or
   copy each entire pack at its key, preserving member offsets and lengths.
   Preserve endpoint, bucket, prefix, chain ID, and validator address across
   the handoff. A mismatch raises [`ErrStoreIntegrity`][namespace-check] unless `--override-object-namespace` is set. [`setShardMeta`][store], [`objectNamespace`][namespace],
   [`packedBackend.upload`][pack], [`packedBackend.get` and `delete`][pack-read]
4. **Verify before reopening.** With pruning paused, compare the replacement
   against a validator-trusted source checkpoint or complete inventory taken
   at the cut. For every retained (commitment, promise hash), compare metadata,
   verify pack membership where applicable, and read the exact payload and
   compare its digest with the source. A public download checks only the first
   readable shard for a commitment. Smoke-test one pre-cutover download if
   the source was nonempty. Accept an empty replacement only for a trusted
   empty source. If the inventory is unavailable, incomplete, or any retained
   shard cannot be recovered, keep service closed and report the missing or
   unverifiable custody. Existing endorsements remain valid. Resume pruning
   and open admission only after verification. [`Store.Get`][store],
   [`routedStorage.Get`][routed], [`packedBackend.removeMembers`][members]

### Settlement

Delegation leaves the [settlement certificate][sequential] unchanged.

## Consequences

- The gateway verifies row assignment. It trusts the operator to verify that the row proofs match the commitment and to keep the shard.
  A dishonest operator can acknowledge invalid or missing rows. Fencing stops new endorsements from that peer but cannot recover data, erase copies, or invalidate released endorsements.
- [`MsgPaymentPromiseTimeout`][timeout-msg] is permissionless. A non-validator now holds every forwarded user-signed promise, including ones the backend later rejects.
  Even after fencing, it can submit an expired, eligible, unprocessed promise and [charge the user's escrow][timeout] without a validator endorsement.
- All shard traffic consumes gateway bandwidth and incurs an extra network
  hop. New endorsements require the gateway, signer, designated app node, and
  active backend to be available.
- Migration accepts unbounded gateway impersonation risk if an operator ever had raw-signer access. It could have pre-signed bindings for its TLS key with arbitrarily distant start dates.
  [`verifyCertAt`][tls-check] checks validity at handshake and caps each window at [365 days plus 10 minutes][validity]. It imposes no horizon on future bindings and checks no revocation.
  An open question is whether a future binding version should require an on-chain binding epoch or a validator TLS-key pin.

## Implementation requirements

- [ ] Retain forwarded upload rows and their memory charge until the last send releases them, even on cancellation. Copy [`BlobShard.Rlcs`][rlcs] or retain its receive buffer too, since the [scatter encoder][scatter] owner-references only rows.
- [ ] Decode private downloads with the [public client's row and proof-segment limits][decode-limits]. Keep each [`DownloadCodec` buffer][decode-owner] until the public send releases its last reference.
- [ ] Persist the active backend pin and cutover state, bind each authenticated connection to its generation, and keep a fenced backend closed across gateway restart.
- [ ] Separate [listener setup from service registration][listen]. Expose only the private service on the backend, key its limits by peer identity, retain the public [`admissionPerIP = 8`][admit] and [`MaxConnectionsPerIP` default of 16][connections], and hold each download reservation through `SendMsg` on both hops.
- [ ] Cap each private call at the earlier of the public deadline and the configured timeout (default 8 s). Measure both transfers, app queries, packed flush, and the [5 s signer timeout][sign-timeout] together against the client's [15 s RPC timeout][rpc-time].
- [ ] At session setup require matching chain ID, consensus key, `MinUploadSize`, `MaxMessageSize`, `MinRowsPerValidator`, and `LivenessThreshold`.
- [ ] Report store health on the authenticated private service. Mark the gateway unready for a failed probe, no successful report within 10 s, fencing, recovery, or active-set exit. After exit, keep serving retained downloads and eligible historical uploads within the last positive budget.
- [ ] Keep the [escrow reservation][cache] after backend rejection. Revalidate retries with the same hash without reserving twice. A [cache sweep][sweep] releases processed promises or those past creation time plus withdrawal delay.
- [ ] Record payload digests at the cut in a validator-trusted inventory independent of replacement storage.
- [ ] Acknowledge duplicates by backing file or object existence for the commitment and promise hash ([`Stat`][stat] or [`HeadObject`][head-object]). This check does not read shard bytes.
- [ ] Observe admission and transport at the public RPC, signing calls at an instrumented signer, and recovery and pruning by exact-key storage inspection.

## Rollout and verification

Expose gateway readiness by failed dependency, admission rejections by reason,
backend RPC latency and status, stale acknowledgments, discarded signatures,
and in-flight signing calls. On the backend expose budget, occupied bytes,
store errors, and recovery mismatches. Record cutover generation and fence
completion so operators can correlate these signals.

- Reject chain, signer, and peer mismatches. Verify duplicate reservations are
  idempotent and competing promises exceeding escrow fail on the designated
  node. Reject uploads with a zero budget, including historical assignments.
- Deliver an acknowledgment after closure and assert the instrumented signer was never
  called. Block an admitted signer across closure and assert its result is
  discarded and the fence waits for it.
- Saturate each hop, check public RPC retry details, and cancel with upload frames still
  queued. Check invalid IDs, oversized responses, and missing shards.
- Reuse a pooled TLS connection across cutover. Restore local, object, and
  packed payloads, including two promises for one commitment. Reject a missing
  marker, missing pack membership, and an unverified empty store. Prune a
  transferred pack one member at a time and check its exact object key survives until the
  last member is pruned and is then deleted.

## Alternatives

An independently signing operator could endorse while the gateway or signer
is offline. Registering a delegate key or including a signed lease in the
certificate would require consensus rules for issuance, rotation, and
revocation. This proposal keeps one signing authority and one active backend.
Concurrent servers for one validator are tracked separately in [PROTOCO-2997][multi].

[registry]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/x/valaddr/keeper/msg_server.go#L23-L57
[signer]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/sign/grpc.go#L143-L178
[startup]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server.go#L128-L170
[deps]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server.go#L228
[health]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server_health.go#L197-L282
[assignment]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server_upload.go#L338-L365
[budget]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server.go#L293-L347
[client-config]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/client_config.go#L40-L47
[dial]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/client.go#L94-L114
[default-dial]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/grpc/fibre_client.go#L104-L154
[tls-check]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/tlsid/tlsid.go#L251-L366
[limits]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server_config.go#L72-L102
[occupancy-adr]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/docs/architecture/adr-029-fibre-upload-rate-limit.md#L97-L143
[memory-adr]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/docs/architecture/adr-031-fibre-request-memory-admission.md#L15-L30
[upload]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server_upload.go#L28-L233
[download]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server_download.go#L19-L84
[parse]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server_upload.go#L271-L304
[shape]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server_upload.go#L370-L410
[verify]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server_upload.go#L309-L321
[app-query]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/grpc/app_client.go#L106-L121
[reserve]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/x/fibre/keeper/grpc_query.go#L94-L148
[cache]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/x/fibre/keeper/local_promise_cache.go#L135-L183
[restart]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/docs/architecture/adr-025-fibre-local-promise-cache.md#L64-L66
[routed]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/store_shard.go#L96-L118
[seed]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server.go#L203-L215
[occ]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/occupancy.go#L49-L65
[promise]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/payment_promise.go#L293-L309
[sign-timeout]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/sign/grpc.go#L23
[flush]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/store_packed.go#L480-L492
[store]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/store.go#L191-L261
[namespace]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/store_object_namespace.go#L14-L23
[pack]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/store_packed.go#L297-L370
[pack-read]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/store_packed.go#L442-L478
[members]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/store_packed.go#L403-L426
[sequential]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/x/fibre/keeper/msg_server.go#L387-L427
[timeout]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/x/fibre/keeper/msg_server.go#L223-L278
[validity]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/tlsid/tlsid.go#L95-L112
[multi]: https://linear.app/celestia/issue/PROTOCO-2997
[prune]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server.go#L219-L223
[namespace-check]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/store_object_config.go#L139-L143
[app-config]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/server_config.go#L232-L238
[app-creds]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/grpc/app_client.go#L42-L51
[cache-config]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/app/app.go#L519
[timeout-msg]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/x/fibre/types/msgs.go#L154-L164
[rlcs]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/grpc/codec_view.go#L61-L66
[scatter]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/grpc/codec_scatter.go#L269-L282
[decode-limits]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/client_download.go#L160-L174
[decode-owner]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/grpc/codec_download.go#L12-L50
[listen]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/grpc/server.go#L100-L146
[admit]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/grpc/admission.go#L19-L22
[rpc-time]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/client_config.go#L137
[sweep]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/x/fibre/keeper/local_promise_cache.go#L246-L260
[stat]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/store_local.go#L99-L108
[head-object]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/store_packed.go#L379-L391
[connections]: https://github.com/celestiaorg/celestia-app/blob/7e39fd5f7/fibre/internal/grpc/server.go#L29
