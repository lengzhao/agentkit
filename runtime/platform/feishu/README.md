# Feishu / Lark runtime boundaries

The adapter owns SDK calls, platform identity and routing, native callback decoding,
CardKit entities/sequences, and native message rendering. Feishu and Lark share
this implementation; their domains and credentials remain instance specific.

Shared or business logic lives outside native rendering:

- `runtime/session/derive.HasUserInstruction` classifies existing session history.
- `runtime/platform/common.KeyedExecutor` bounds ingress work and preserves FIFO
  order within a chat. Lark uses 8 active jobs and 256 waiting jobs. Shutdown
  cancels active work and discards waiting work; jobs must honor cancellation.
- `runtime/cardcompat` translates legacy delete-mode cards and form submissions.
  The renderer handles typed forms and checkboxes without knowing their commands.
  Existing command names and callback values remain compatible with downstream
  producers.
- `runtime/larkevent.ReceiptSummary` formats the safe event receipt fields;
  subscription, parsing and event delivery remain native adapter responsibilities.

## Delivery semantics

Ordinary IM Create/Reply uses one write boundary. A confirmed expired-token rejection can
refresh credentials and retry. A lost response, transport failure, or ambiguous
server result is an unknown write: it can already have committed, so neither
retry nor another final-message fallback is safe. An unsuccessful Reply is not
silently converted into a new parent-chat message. Read/update retries and
CardKit entity creation have separate policies. Event-topic root creation retains
its stable UUID and existing retry policy; it does not use an unkeyed retry.

Ingress dedup records successful admission to the process-local queue. Queue
rejection leaves the event retryable. Admission is not durable processing:
shutdown, restart or a failing handler can still lose accepted work. Callback
acknowledgment does not promise exactly-once business execution.

Attachment buffering uses one entry table and generation-checked expiry. Saved
workspace references retain their ingress cwd; deferred input retains opaque staged
sources. Queue delivery gets its own source lease, so buffer expiry/shutdown cannot
invalidate accepted input. Queue rejection releases only that lease and preserves
the pending input. Saved and staged input are consumed only after queue acceptance.
Interaction submission tracking, reaction identity and CardKit sequencing remain
separate state with different lifetimes; no general workflow framework is added.

Progress cards consume native outbound events and typed tool results directly.
The unused prefixed-string progress payload protocol and its legacy entry
inference have been removed. Tool-result formatting stays local until another
platform needs the same behavior.

Each stream keeps one active progress-card handle. The obsolete body/progress
card queue, eviction bookkeeping, and Markdown-only progress renderer have been
removed; turn-end replacement and stale-message recall remain explicit.

## Lifecycle and configuration checks

The first Receive owns the transport lifetime. Terminal HTTP/WebSocket errors
reach Receive; SDK recoverable WebSocket reconnections remain SDK-owned. Exit
cancels ingress workers and clears attachment/stream timers before transport
cleanup finishes. Card callbacks use the bounded ingress executor (separate
interaction keys), while permission replies retain their direct broker path.
Delivery budgets may outlive enrichment timeouts, but not their platform worker.

After overlays, interpolation and pruning, the configuration loader checks that
Lark/Feishu/Slack effective slash scope (`runnerSessionScope`, falling back to
`sessionScope`, then `channel`) matches its runner's `sessionScope`, including
platforms nested in multiplex. A mismatch fails resolution with the leaf path.
Existing configuration names, defaults and PluginKit construction remain intact.
