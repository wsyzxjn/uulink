# Advanced configuration

Existing configuration files continue to work. Add only the settings you need to
your local `config.json`; restarting uulink applies them to new connections.
An [example](../config.advanced.example.json) shows the available groups. It does
not contain login credentials and should be merged with your existing file.

## Control API

The optional `api` object enables an HTTP control API for managing logins,
devices, tunnels, mappings, configuration, and live session telemetry from a
standalone web dashboard (`uulink-web.tar.gz` or `web/`). It is disabled by
default.

| Field | Default | Purpose |
| --- | --- | --- |
| `api.enabled` | `false` | Start the HTTP control API alongside tunnel commands, or standalone when running `uulink` with no subcommand |
| `api.listen` | `127.0.0.1:19800` | TCP address and port for the HTTP server |
| `api.token` | generated | Bearer token required in `Authorization: Bearer <token>` on `/api/*` |

Token precedence is `api.token`, then the `UULINK_API_TOKEN` environment
variable. When both are empty, uulink generates a random token on startup,
persists it to `api.token` in the active config file, and prints it to stderr
(outside the in-memory log stream).

When `api.enabled` is `true`, running `uulink` with no subcommand starts the
control API as a standalone daemon so tunnels can be created and stopped from
the dashboard. Starting a tunnel from the CLI (`serve`, `connect`,
`share serve`, or `share join`) with `api.enabled: true` also exposes that
tunnel alongside dynamically managed tunnels.

## Client compatibility

| Setting | Purpose |
| --- | --- |
| `version_name` | Client version used by REST requests, the User-Agent and the connection handshake |
| `version_code` | Build number used by REST requests and the User-Agent |
| `streamer_version` | Streaming protocol version used by signaling and relay reports |
| `platform` | `1` for the Windows compatibility profile, `4` for macOS; omitted/`0` selects Windows on Windows and macOS elsewhere |
| `api_base_url` | Alternate API endpoint, normally left unset |

The precedence for versions is environment, then configuration, then the bundled
compatibility profile. The environment variables are `UULINK_CLIENT_VN`,
`UULINK_CLIENT_VC`, and `UULINK_STREAMER_VERSION`. All connection paths, including
reconnections and additional pooled sessions, use the same resolution rules.

The bundled defaults are macOS `4.48.4` / build `636`, Windows `4.48.4` / build
`6020`, and streamer `V4.14.2`. These are known compatibility baselines, not a
claim that every future official release remains compatible without changes. A
newer version string alone does not implement new upstream protocol features.

`client_profile` can override `package_name`, `channel`, `language`, `country`,
`release`, `operator`, `user_agent_os`, `user_agent_suffix`, and
`websocket_user_agent`. The HTTP User-Agent is generated from the resolved version
and build number. `signing_key` overrides the API protocol signing material for
both normal API calls and relay reports; it is normally left unset. It is not a
replacement for the account's login token. Profile values are not shared with a
peer or included in published share configurations.

## Device registration

Optional `devices.mac` and `devices.windows` objects override registration
metadata. Supported keys are `os`, `memory`, `cpu`, `video` (a string array),
`resolution`, `screen`, `system_name`, `system_version`, `model`,
`model_identifier`, `model_number`, `base_board`, and `dpi`.

Omitted values keep the compatibility template. The macOS template describes an
M4 Mac; the accountless Windows template describes virtual hardware. These are
explicit upstream registration profiles, not hardware detection results.
Registration follows the selected `platform` in both `serve` and accountless
`share serve`, including login bootstrap and pooled sessions:

| Platform | Registration endpoint | Controllability endpoint |
| --- | --- | --- |
| `1` (Windows) | `/api/v1/device/windows/init` | `/api/v1/device/controllable` |
| `4` (macOS) | `/api/v1/device/macos/init` | `/api/v1/device/mac_controllable` |

Guest sessions carry their registered platform explicitly, so later requests do
not guess the platform from a client ID or the host OS. Both platform flows have
been checked against the official registration, guest and room APIs.

Unbound identities are saved with `unbound_platform`. Changing platforms creates
a fresh compatible client/device identity; a share's connect ID can therefore
change. Existing Windows `MG-` identities are reused when Windows stays selected.
The ordinary `serve` command saves the identity returned by registration while
preserving later edits to the configuration. An accountless `share serve` saves
its device under `unbound_client_id`, `unbound_device_id` and `unbound_platform`.
The account's primary device and login remain available to other tunnels.
Failed registrations do not replace saved IDs. Device IDs, client IDs and the
derived MAC remain unique to the installation; metadata cannot replace them.
`hostname` still controls the name.

## Network tuning

All fields below belong inside `network`. Units are part of each field name.
Omitted numeric fields, or `0`, select their defaults. Negative and excessive
values are rejected before starting a connection. Login/config saves may make
resolved network defaults explicit in the saved file.

| Field | Default | Accepted nonzero values |
| --- | --- | --- |
| `api_timeout_seconds` | 60 | 1–3600 |
| `signaling_timeout_seconds` | 10 | 1–3600 |
| `control_ack_timeout_seconds` | 15 | 1–3600 |
| `transport_timeout_seconds` | 30 | 1–3600 |
| `connect_timeout_seconds` | 10 | 1–3600 |
| `half_close_timeout_seconds` | 60 | 1–86400 |
| `keepalive_seconds` | 30 | 1–3600 |
| `udp_buffer_bytes` | 4194304 | 1–67108864 |
| `udp_idle_timeout_seconds` | 60 | 1–86400 |
| `path_probe_interval_seconds` | 0 (off) | 1–3600 |
| `enable_quic` | `null` (auto) | `true`, `false`, or `null` |
| `sctp_receive_buffer_bytes` | 4194304 | 1–67108864 |
| `sctp_min_cwnd_bytes` | 131072 | 1–16777216 |
| `sctp_cwnd_ca_step_bytes` | 32768 | 1–16777216 |
| `sctp_rto_max_ms` | 1500 | 1–60000 |
| `session_limit` | 16 | 1–64 total sessions, including the primary |

`api_timeout_seconds` controls the API HTTP client. Relay reports additionally
retain a 10-second request deadline. `signaling_timeout_seconds` covers the
WebSocket handshake, initial gateway packet and namespace connection.
`transport_timeout_seconds` covers readiness of primary and pooled data channels.
`connect_timeout_seconds` and `half_close_timeout_seconds` apply to forwarded TCP
connections. OS socket buffer sizes remain subject to the OS's own limits.

Each TCP connection has a reliable, ordered WebRTC data channel. Pion blocks writes when the shared SCTP send queue is full.
`sctp_cwnd_ca_step_bytes` controls how far the local sender increases its window
in congestion avoidance. For a download, change it on the endpoint sending the body.

`stun_servers` controls STUN discovery on the serving peer:

- Omitted or `null`: use automatic discovery. When answering a new connection,
  prefer the gateway's `be-controlled` ICE metadata for that controller, then
  the `room_info` ICE list. If neither supplies valid STUN URLs, use the bundled
  compatibility addresses as a last resort.
- A nonempty list, such as `["stun:your-stun-host.example:3478"]`: use exactly
  this list, overriding discovery and the fallback.
- `[]`: disable STUN queries, including dynamic discovery and the fallback.

The gateway list is held only in the current peer's memory and refreshed by new
signaling metadata. It is not persisted to the config and does not require a
separate API login or periodic polling. Updates are applied when creating a new
peer connection; existing transfers are not interrupted to change their STUN
servers. A control event with mismatched connection IDs is not used for the offer.

Logs report `controlled STUN source=be-controlled`, `room_info`, `config` or
`fallback`, plus the server count. TURN entries, credentials and malformed URLs
are excluded from this STUN list. Controller TURN discovery continues to use its
upstream control reply.

If an earlier config save wrote the old STUN addresses explicitly, set
`network.stun_servers` back to `null` to enable automatic discovery. Config saves
now preserve `null` as automatic and `[]` as disabled.

The local integration suite verifies that a serving peer sends actual STUN
binding requests to a URL delivered by a fake gateway, then carries TCP data
through the established WebRTC connection. Production gateway validation is a
separate opt-in test; local tests do not establish acceptance of the current
production event payload.

Relay diagnostics: warnings from Pion's TURN client, such as a rejected
allocation refresh, a failed channel bind or a full relay receive buffer, are
logged as `turnc WARNING:` lines next to uulink's own output. `-log-level error`
hides them. Pion's `PION_LOG_<LEVEL>=<scope,...|all>` variables still override
each scope, for example `PION_LOG_DEBUG=ice,turnc` to trace candidate checks and
TURN refreshes. The periodic `connection status` line reports the selected
candidate pair, including the relay address, RTT and byte counts.
Once SCTP is established, the same line reports the sender's congestion window
(`sctp_cwnd`), remaining credit from the peer's receive window (`sctp_rwnd`),
smoothed SCTP RTT (`sctp_srtt`) and buffered user data (`sctp_buffered`).
The control API exposes `sctp.congestion_window_bytes`, `sctp.receiver_window_bytes`,
`sctp.smoothed_rtt_ms` and `sctp.buffered_amount_bytes` in `GET /api/tunnels`
for a tunnel with primary peer telemetry. The buffered count includes pending
and in-flight data. During a transfer, sample this endpoint
once per second and use the changes in `bytes_sent` and `bytes_received` for
forwarded application throughput. Each session also records its own SCTP values
in the periodic connection log. The `session_stats` array lists each session's ID,
selected ICE endpoints, active stream count, SCTP windows, RTT and ICE byte counters.
Peer counters include transport overhead. The tunnel-level byte counters measure
forwarded application data. Manual multi-share pools also expose this array.

A tunnel reports `running` once its data channel and configured listeners are
ready. A share code can already be available while the tunnel is `starting`.
The controller logs the duration and cumulative time in milliseconds for
`room_join`, `signaling`, `control_handshake` and `forwarding_ready`. The first
application response can be timed by sending a request through the listener.
The served endpoint sends its IP and echo-server reports in the background
and logs their combined duration as `relay_reports`.
Both peers emit an additional `[startup]` line when their control channel opens.
`ice_selected_ms` measures from local peer connection setup to the first selected
ICE pair. `dtls_ready_ms` is the subsequent interval until DTLS connects, and
`control_open_ms` is the remaining interval until the control data channel opens.
`transport_total_ms` measures all three intervals with the same clock.

To allow a target above 16 sessions, set `network.session_limit` on both ends,
then choose a target with `sessions`/`-sessions`. Increasing the limit alone does
not create more sessions. The default automatic target stays 4 (or the lower
configured limit). Remote expansion requests cannot exceed the serving endpoint's
target or the absolute resource guard of 64 sessions. Older peers keep their own
limits and may return fewer sessions.

## Developer notes: protocol constants and experiments

The UU gateway's signaling handshake uses the protobuf encoder in
`pkg/proto/gvpb/handshake.go`. ConnectOptions carries the peer's device ID,
version and capabilities. Socket.IO allocates the ACK IDs for the control reply.

Both tunnel endpoints must run a uulink version that supports the native
data-channel protocol. The controller opens one `control` channel for session
management. Either peer can open a reliable, ordered `tcp` channel for a new
connection. Its first text message contains the target as `host:port`. The
receiver validates the target against its local policy and dials it.
A rejected or failed dial closes that channel. Each binary message then
carries TCP bytes, with an empty binary message marking EOF in that direction.
The other direction can continue until its own EOF. After a half-close,
`half_close_timeout_seconds` counts idle time since the last forwarded data.

## Transport mappings

`POST /api/tunnels` uses the saved mappings when both `mappings` and
`use_config_mappings` are omitted. An explicit `mappings` list supplies the
local listeners, including an empty list for inbound-only forwarding.
`use_config_mappings: false` also starts without local listeners when no list
is supplied. `PUT /api/config` updates the supplied settings, including
individual fields in `network`. Omitted fields keep their saved values.

`-mapping udp/5353:53` forwards UDP datagrams. The equivalent mapping in the
configuration editor or API has `"protocol":"udp"`, `"local_port":5353` and
`"remote_port":53`. TCP is the default. When both peers negotiate QUIC with
datagram support (`uulink-mux/1`), each UDP source runs over zero-retransmission
RFC 9221 QUIC `DATAGRAM` frames (with unreliable fragmentation for oversized
packets); otherwise it falls back to an unordered WebRTC DataChannel with zero
retransmissions. Empty datagrams and message boundaries are preserved. The
target and allowed ports are checked at the receiving end. Each listener
supports 256 concurrent UDP sources and queues up to 512 datagrams or 1 MiB per
source. `udp_ingress_dropped` counts packets discarded locally when admission
or queueing fails. Associations expire after the configured idle timeout in both
directions.

Automatic mappings prefer healthy sessions and avoid stalled or degraded paths:
on QUIC sessions the scheduler tracks windowed packet loss, RTT inflation and
path probe timeouts, and in pools of 3 or more sessions flags extreme latency
outliers relative to the pool median. On a tie, the sender picks the lowest
effective delay (or estimated SCTP queueing delay). Persistently degraded
expansion slots in auto-expanded relay pools are automatically evicted (with
warmup, cooldown, and healthy-peer guards) and replaced with fresh allocations.
`GET /api/tunnels` exposes each session's one-based `slot`, selected ICE packet
counts, and the number of direct candidate pairs checked successfully or marked
failed. The route reason identifies a server requirement, a local relay policy,
or the ICE result. The counters describe observations on this endpoint.

Set `network.path_probe_interval_seconds` to sample end-to-end delivery on a
separate unordered channel with zero retransmissions. `session_stats[].probe`
reports completed samples, two-second timeouts and the last successful RTT.
The timeout fraction measures missed or late round trips in either direction,
including local queues. One endpoint can enable sampling independently.

### QUIC and BBR transport builds

Release binaries, Docker images, and local builds produced via
`python3 build/quic/go.py build -o uulink ./cmd/uulink` include QUIC TCP and
QUIC `DATAGRAM` (RFC 9221) UDP forwarding with BBR congestion control (plus BBR
pacing for SCTP fallback and `-official` tunnels). On these builds,
`network.enable_quic` defaults to enabled when omitted or `null`: when both
peers advertise support, each forwarded TCP connection uses one bidirectional
QUIC stream and UDP flows use QUIC `DATAGRAM` frames on the selected ICE
candidate pair, authenticated with the session's verified WebRTC certificates.
Control signaling continues over its WebRTC DataChannel.

Compatibility and overrides:

- A legacy or SCTP-only peer automatically falls back to SCTP without error.
- An older QUIC peer (`uulink-tcp/1`, e.g. `v0.6.1`) still negotiates QUIC TCP
  while UDP automatically falls back to WebRTC DataChannels.
- `-official` tunnels always use the official SCTP FILE channel.
- Set `"enable_quic": false` inside `network` to force SCTP on a QUIC build.
- On a plain `go build` without the QUIC helper, omitted/`null` `enable_quic`
  uses SCTP, while an explicit `"enable_quic": true` fails fast with a
  configuration error before starting a native tunnel.

`GET /api/tunnels` reports the selected protocol in `session_stats[].tcp_protocol`,
and periodic connection status logs print `tcp_protocol=quic quic_srtt=... quic_lost=...`
(plus `quic_loss=...%` when windowed loss is nonzero) for QUIC sessions. For
QUIC sessions, `session_stats[].quic` includes wire bytes, sent/lost packets,
windowed loss rate, minimum and smoothed RTT, and whether QUIC datagrams were
negotiated. Run the QUIC/BBR integration suite with
`python3 build/quic/go.py test ./pkg/peer/...`.

### Single-stream bonding with Aggligator

Use two ready uulink sessions and install Aggligator's `agg-tunnel` on both
ends. On the client configure two listeners for the same Aggligator server,
each pinned to a different pool slot. A mapping with an unavailable slot
declines new connections until the slot is populated.

```json
{"mappings":[
  {"local_port":15001,"remote_port":15000,"session_slot":1},
  {"local_port":15002,"remote_port":15000,"session_slot":2}
]}
```

On the serving side publish only the intended target port through Aggligator.
Its listeners can bind to all interfaces. Use host firewall rules or an
isolated network namespace to restrict access to both tools' listening ports.

```sh
agg-tunnel server --no-monitor --tcp 15000 --port 8080
```

On the client run the following command, then connect the application to
`127.0.0.1:18080`. Aggligator handles packet distribution, acknowledgements
and in-order delivery across the two uulink sessions.

```sh
agg-tunnel client --no-monitor -4 --tcp-link-filter none \
  --tcp 127.0.0.1:15001 --tcp 127.0.0.1:15002 --port 8080:18080
```

### WireGuard TUN access

Use an existing WireGuard interface at each endpoint. On the serving side
configure WireGuard to listen on UDP 51820. On the controller add a uulink
mapping `-mapping udp/51821:51820` and set the WireGuard peer's `Endpoint`
to `127.0.0.1:51821`. Give the two interfaces distinct tunnel addresses and
configure their public keys and `AllowedIPs` for the desired peer addresses.
For an idle connection receiving traffic from the serving side, set
`PersistentKeepalive = 25` on the controller, below the UDP mapping idle timeout.
WireGuard owns the TUN interface and routes. uulink carries its UDP packets.

## Official port mapping

For a same-account device, select `-official` on the uulink endpoint that
talks to a UU Remote peer. To connect to an existing official mapping,
use its numeric rule ID and its target host and port. For example, substitute
the device and mapping IDs in this invocation with the values for your peer.

```sh
uulink connect -device "$DEVICE_ID" -official -rule-id "$RULE_ID" -mapping 1445:445
```

`uulink serve -official` accepts the same channel family. The control API
accepts `"official":true` when starting a same-account `connect` or `serve`
tunnel. Both directions share the normal target-host and allowed-port policy.
The official mode uses one session and supports TCP. Its FILE channel carries
the port-mapping protobuf with SYN, SYN_ACK, DATA, DATA_ACK and FIN. The sender
waits for SYN_ACK. The receiver acknowledges DATA after writing it to TCP.
uulink controllers and controlled peers allocate outgoing stream IDs from
separate ranges and reserve low IDs for peers that count up from one. Either
end can open a connection for the same rule while the other is opening one.

The wire tests include captured official CONNECT, DATA and FIN messages.
On December 2, 2026, the uulink controller forwarded TCP through the official
macOS 4.48.4 (636) controlled client. A loopback echo service returned 64 KiB
and 4 MiB of random data with matching SHA-256 hashes over SCTP. With the
official desktop client in the controller role, its offer advertised Mix-KCP v2
and QUIC. It also opened the FILE channel over SCTP when uulink answered with
SCTP alone. A mapping initiated by the uulink controlled peer in that desktop
session timed out. A separate three-round test paired this build with v0.4.1
and swapped controller roles. Both ends opened the same rule concurrently.
All twelve 8 MiB transfers completed TCP half-close and matched SHA-256.

## Protocol experiments

Experimental commands require `go build -tags experiments ./cmd/uulink`.
`-mixkcp` requires `-mixkcp-frame PATH`, where
PATH contains a complete encoded UDP datagram supplied by the operator. A sample
session header or first-byte value is never substituted automatically. The tool
does not construct ciphertext from plaintext, and a reply is not classified as
SYN_ACK from an undocumented byte value. This is a raw replay diagnostic, not
working UDP port forwarding; upstream acceptance is not guaranteed.

`uulink debug inspect-frame -input frame.bin` reads an unpacked port-mapping
protobuf or a PCK v2 transport datagram offline. UU Remote 4.48.4 uses the
four bytes `PCK\x02` before a 24-byte KCP header. The `V3` seen in hex dumps
is part of the little-endian conversation ID `0x00023356`. The inspector
reports `conv` and an ordered `segments` array. Each segment includes its
command, fragment count, window, timestamp (`ts`), sequence number (`sn`),
next unacknowledged sequence number (`una`) and payload length. The supported
commands are PUSH, ACK, WASK, WINS and the observed retransmitted PUSH (`0x55`).
Other vendor commands return an explicit error.

The `-format mixkcp` option describes the leading byte and size breakdown of
five historical UDP samples with 17 repeated bytes after the first byte.
Their transport identity remains undetermined. Use `auto` or `pck` for the KCP
segments produced by the official library.

Relevant offline checks:

```sh
go test -race ./...
go test -race -tags integration ./...
go test -race -tags 'integration experiments' ./...
go vet ./...
go vet -tags experiments ./cmd/...
```

Integration tests use local fake gateways and loopback peers. They establish
configuration propagation, framing compatibility and local TCP forwarding, not
current acceptance by the production UU service.
