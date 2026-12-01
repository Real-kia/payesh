# Node protocol v1

This is the authenticated node↔hub envelope used by `payesh-agent`. The node
opens one persistent TLS WebSocket; messages are bidirectional after it opens.
Browser/API sessions never share this channel.

## Connection and identity

- TLS uses the installed enrollment trust anchor. Each node has one certificate
  and stable random `server_id`; hostname and IP are never identity keys.
- A new random `collector_epoch` is generated on every agent start. `sequence`
  increases within an epoch and starts at zero.
- The hub permits one active controller per node. Duplicate, revoked, expired,
  or replayed identities fail closed and require authenticated re-enrollment.
- Heartbeats are independent of metric cadence: send every 30 seconds and mark
  stale after 90 seconds. Reconnect uses jittered exponential backoff capped at
  60 seconds.

## Envelope

```json
{"protocol":"payesh.node.v1","message":"hello","request_id":"…","sent_at":"2026-09-08T00:00:00Z","body":{}}
```

The envelope has a bounded body and maximum frame size. Unknown message types
are rejected with a typed error. `request_id` is required for jobs and allows
idempotent acknowledgement.

Shared Go payloads are `Hello`, `Heartbeat`, `SampleBatch`, `Acknowledgement`,
and `Cancellation`; `SampleBatch` is capped at 200 samples/gaps and the
envelope body at 1 MiB. These types are the required payloads for the matching
`message` values and are not arbitrary command JSON.

`hello` includes software version, protocol range, architecture/platform,
capabilities, a bounded typed installed-module ID/version inventory, and
configuration revision. The hub rejects a range that does not include its
supported `v1` protocol before establishing the node channel. `sample` contains
the `NodeMetricSample` fields plus integer counters. It deliberately excludes
`received_at`: the hub assigns that
field only when it durably accepts a sample, producing the `MetricSample` record
returned by the API. Source observation and hub receipt timestamps are stored
separately. If the source clock is ahead of the hub, the sample is preserved and marked with
`timestamp_uncertainty: source-clock-ahead`; timestamp ordering is not a
validity gate.

## Delivery

Samples are acknowledged only after durable hub acceptance. The hub deduplicates
`server_id + collector_epoch + sequence`; retransmission after lost ACK is safe.
`through_sequence` advances only through the highest contiguous durable coverage
sequence in the collector epoch, starting at sequence zero. A coverage interval
is either a durable sample or an explicit node-reported loss gap (for example a
bounded spool eviction); an unreported hole is never covered. If neither a
sample nor an explicit gap reaches sequence zero, the hub reports a retryable
sequence-gap result instead of claiming a cumulative acknowledgement. An
out-of-order sample is retained, but a missing sequence is never implied to
have been acknowledged.
The node spool is batched, oldest-first, capped at 32 MiB, and reports an
explicit coverage gap when eviction occurs. Heartbeats, ACKs, cancellations,
and safety messages take priority over logs/downloads. Queues and concurrent
streams are bounded.

Jobs carry target identity, expiry, idempotency key, and expected configuration
revision. Expired or conflicting jobs fail explicitly on reconnect; old commands
are not silently applied.

## Relay extension

Nodes advertising the `relay` capability receive an optional `relay` object in
sample acknowledgements: `{"enabled": bool, "port": int, "grants": [...]}`.
Each grant has a `username`, the hex SHA-256 of its password
(`password_sha256`), the exact `host:port` `destinations` it may open, and an
optional `expires_at`. When enabled, the node runs an authenticated HTTP
CONNECT relay on `port`; a tunnel needs Basic credentials matching a grant and
a destination that grant names. `enabled: false` stops the relay. An absent
field means "unchanged", so a transient hub-side lookup failure never stops a
relay other servers depend on. The hub omits the field for nodes without the
capability. TLS between a relayed node and the hub runs end to end inside the
tunnel; the relay never sees plaintext.

## Sampling policy extension

Nodes advertising the `sampling-policy` capability can receive optional
`sampling_interval_seconds` (5–3600) in authenticated sample acknowledgements.
It controls future collection without changing sequence numbers or dropping
already collected samples. Heartbeats remain independent. The hub omits this
field for older nodes, whose strict decoders reject unknown fields. Policy can
be included on a retryable rejected batch so storage pressure also slows
future collection while the existing batch remains in the spool.

## Interface addresses extension

Nodes advertising the `addresses` capability receive `"addresses": true` in
sample acknowledgements. Only then do they send an `addresses` message with
the body `{"addresses":["198.51.100.7","2001:db8::7"]}`: once per connection
and again when the list changes, reading interfaces at most every 10 minutes.
Loopback, link-local and container or VPN bridge interfaces are left out. The
hub keeps at most 32 valid addresses, public ones first, accepts at most one
report per minute per connection, and shows them next to the configured
address and the connection source. Older hubs never ask, so they never see
the message; older nodes never advertise the capability.

## Transport port migration extension

The default node channel uses TLS on port 9797, independently of dashboard
access. Agents advertising `transport-migration` receive `hello_accepted`
after their identity and inventory are accepted. The hub may then send
`transport_migrate` with a typed body `{"url":"wss://hub.example.com:9798/node/v1"}`.
Older agents receive neither extension message.

The agent accepts only a new port on the same hub hostname, with no URL
credentials, query, or fragment. It probes an authenticated TLS/WebSocket
upgrade without sending a second `hello`, preserving the one-controller rule.
It saves the verified endpoint with the previous address as a fallback before
reconnecting. `hello_accepted` on the new connection clears that fallback.
Failures leave the working endpoint available and send `transport_result`
with a bounded `error` string. The hub retries proposals every 30 seconds,
including after an offline node returns to a retained previous endpoint.

Migration progress uses authenticated connections on the actual local listener
port and persists across hub restarts. Previous endpoints can be retired only
when all enrolled, non-revoked nodes have reached the current node port.


## Node module lifecycle and IP traffic

A node with a privileged helper advertises `module-lifecycle`. The hub sends
a typed `module.lifecycle` action using the existing request and response
correlation. For install and update, bounded `module_archive` frames carry
consecutive archive chunks before the action. The node privileged helper
verifies the manifest signature and archive digest before applying the
lifecycle action and returns its durable module revision.

A node advertising `ip-traffic-observations` sends `ip_traffic` snapshots
after the hub accepts the extension in `hello_accepted`. The agent reports
the active module's most recent 15-second sample. The hub associates each
snapshot with the certificate's server ID and returns `ip_traffic_ack` after
persistence. An empty snapshot clears current counters for that node. The
agent keeps the latest local snapshot across reconnects, and an unavailable
connection can leave gaps in the hub's one-hour history.
