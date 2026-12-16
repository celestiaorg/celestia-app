# ADR 031: Fibre Request Memory Admission

## Changelog

- 2026-10-19: Initial version
- 2026-12-10: Downloads shrink their reservation to a bound derived from the recorded shard size (PROTOCO-4104)

## Status

Proposed

## Context

gRPC buffers a whole request message (up to `MaxRecvMsgSize` ≈ 132 MiB for Fibre) before the handler runs, and Fibre's RPCs (`UploadShard`, `DownloadShard`, gRPC health) are unauthenticated at that point. Receive memory was bounded only by `max_connections × max_concurrent_streams × 132 MiB`, coupling memory to connection caps that are themselves a pre-auth DoS.

## Decision

Admit every request against a global FIFO byte budget (`max_request_memory`, default 16 GiB) before its body is read.

- **Unary methods as stream handlers.** Every unary method of the Fibre and health services is registered as a stream handler that admits, then runs the generated handler, whose decode step reads the body. Clients are unchanged. Streaming methods are not registered (health `Watch` is unsupported anyway), so grpc rejects them before reading a body.
- **Reserve max, then shrink.** A request reserves one max message, since its size is unknown until decode, then shrinks to the decoded size and holds that until the handler returns.
- **Downloads hold what they read.** `DownloadShard` keeps its max reservation after decode, then, before reading the shard payload, shrinks it to three times the shard size recorded in the store's marker plus what an object storage GET holds (its read buffer and its connection's buffers), so small downloads do not pin a max message each. Shards whose size is unknown (legacy or unreadable markers) keep the max. The response is sent uncompressed, since a compressed copy would sit outside the reservation. The reservation never grows back and is held until the handler returns and the response is queued. It is tied to the handler, not the stream context: a client reset cancels the context while the store read is still running. Concurrent object storage GETs are capped at 512, the size of the idle connection pool, so a flood of small downloads waits for a slot rather than opening unbounded outbound sockets; uploads are not gated by this cap.
- **Bounded wait.** A request waits up to 3s for budget, then gets `ResourceExhausted` with a ~1–2s `RetryInfo`. Past 256 waiters it is rejected immediately.
- **Per-IP receive cap.** At most 8 requests per source IP (IPv6 by /64) may be admitted and still receiving, so one source cannot pin the budget with stalled bodies.
- **Request deadline.** An `InTapHandle` deadline of 60s per stream releases a stalled sender's reservation. It is a backstop, well above the client's 15s `RPCTimeout`, so slow honest max-size uploads are not cut off.
- **Static receive windows** (64 KiB stream / 16 MiB connection) disable BDP tuning; a paused stream holds at most its window.
- Rejections are counted on `fibre.server.request.rejected{method,reason}` with reasons `per_ip`, `memory_timeout`, `memory_overflow`.

### Connections

With memory bounded by the budget, `netutil.LimitListener(max_connections)` (default 16), which let one peer hold every slot (PROTOCO-2220) and blocked downloads during uploads (PROTOCO-2706), is replaced by a listener with a fixed global fd-safety cap (4096) and `max_connections_per_ip` (default 16, IPv6 by /64). Over-cap connections are closed at once; rejecting the newcomer is preferred over evicting an existing connection, which would let an attacker churn honest peers. `max_connections` is deprecated and ignored, and `max_concurrent_streams` defaults to 100.

## Consequences

- Receive memory is bounded by the budget, independent of the connection count; oversized requests on any method are gated before they are read.
- `max_request_memory` bounds buffered request bytes, not RSS: decode and verification allocate on top, so it is set well below host RAM.
- Every upload costs a full max message of budget while it is received.
- Download send tail: unary `SendMsg` queues the whole response and returns, so the reservation is released while a slow reader is still draining it. Those bytes sit in grpc's send buffer outside the budget, bounded by flow control and `MaxConnectionAge`. Chunked (server-streaming) downloads would close this; that is separate work.

## Alternatives

- **Tighter connection caps** keep memory coupled to connections and remain a pre-auth DoS.
- **Admission in `InTapHandle`** would run on the connection's reader goroutine, which must not block; the tap only sets the deadline.
- **Reserving by a declared size** before decode is unenforceable without authenticating the sender first.

## References

- PROTOCO-3014: request memory admission.
- PROTOCO-3351: download response accounting.
- PROTOCO-4104: download reservations sized by the shard.
- PROTOCO-2220, PROTOCO-2706: connection limits.
- ADR-029: Fibre upload occupancy (disk) limiting.
- `fibre/internal/grpc/{admission.go,conn_limiter.go,server.go}`.
- `fibre/{server_download.go,store.go,store_object.go,store_object_config.go}`: download reservation sizing and object GET slots.
