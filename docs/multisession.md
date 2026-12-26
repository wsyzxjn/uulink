# Relay pool verification

The pool has three distinct failure boundaries.

| Traffic | One session disappears while another works | Last path disappears |
| --- | --- | --- |
| Ordinary TCP | Streams on other sessions stay open. Streams lost with the session need an application retry. A new channel open can retry once before any target is sent. | Normal room recovery |
| Bonded TCP | QUIC retransmits outstanding data over the remaining paths. | No stream continuity guarantee |
| Unpinned UDP with migration | A new channel attaches to the same connected UDP socket on the receiving peer. Packets in flight can be lost. | No endpoint continuity guarantee |
| Pinned TCP or UDP | Only the requested slot is eligible. If that slot fails, new flows wait for the application to retry after replenishment. | Normal room recovery |

The original room participates in forwarding just like an expansion room.
After its loss, the remaining control channels can request additional rooms.
An existing connection can continue while the original share is unavailable
for a fresh join. If an automatically expanded tunnel loses its last session,
the normal top-level retry opens a new room. Manual multiple-share pools
continue using their per-share retry loops.

## Local checks

From the project root, use the same build helper as the release pipeline.

```sh
go test -race -tags 'integration experiments' ./cmd/... ./pkg/...
python3 build/quic/go.py test -race ./cmd/... ./pkg/...
python3 build/quic/go.py test -race -count=1 -run '^Test(UULinkBBR|RACK_|ProcessSelectiveAck)' github.com/pion/sctp
UULINK_WAN_BENCH=1 python3 build/quic/go.py test -v -count=1 \
  -run 'TestWANBondDelivery|TestWANPoolPressure|TestWANMixedPoolSmartScheduling' ./pkg/peer
UULINK_WAN_MATRIX=1 python3 build/quic/go.py test -v -count=1 \
  -run '^TestWANTransportMatrix$/^wan_160ms_(clean|asymmetric|reord1|loss0[.]5)$' ./pkg/peer
```

The integration suite uses loopback peers. It checks the target-facing UDP
source address before and after removing the active path and after sustained
degradation. The bonding check removes one path during a random TCP transfer,
adds another path and compares the SHA-256 returned after a TCP half-close.
The WAN benchmark uses the project's WebRTC network emulator, including its
per-link serialization delay and independent packet loss. It measures payload
throughput and verifies the data. It does not contact UU.

The transport matrix uses the same WebRTC settings as the CLI and
overrides the socket and SCTP receive buffers to 16 MiB. It sends 8 MiB
on one stream, then 8 MiB across four streams. Each body has a SHA-256
check. The asymmetric case limits the return path to 2 Mbps while keeping
150 Mbps in the download direction. The reordering case advances 1% of
packets by 10 ms. The probes run during the single-stream transfer.
`return_packets` counts all packets in the reverse direction during
emulation, including control traffic.

To isolate the time it takes to regain capacity, run
`TestWANPoolPressure/recovery` with `UULINK_WAN_BENCH=1`. It keeps the same
three downloads open, raises the shared sender link from 15 to 100 Mbps
after six seconds and records 18 consecutive windows. Each window lasts
at least one second and ends with a completed small HTTP request. The
receiver reports forwarded bytes divided by actual elapsed time. The
sender reports its current budget at the end of the window. A zero budget
means unrestricted sending. The test then measures another 120 requests.
It fails if a download ends early or a probe returns the wrong body.

## Two-host relay check

Use two test hosts with access to UU Remote, and a QUIC build on both. Keep
the serving host's test configuration separate from normal tunnel settings.
Set `network.bond_tcp` to `true` for the bonded run. Use an otherwise empty
configuration with no saved mappings. Both loopback targets use the same
numeric port with different protocols.

On the serving host, start the echo fixture in one terminal and uulink in
another. The UDP reply appends the sender's IP and port to the request.
The sharing command creates a temporary test entry and restricts forwarding
to the echo port. Keep its credentials private.

```sh
python3 cmd/uulink/testdata/pool_echo.py 37903
./uulink share serve -config serve-test.json -custom -allowed-ports 37903
```

On the controller host, use a private test configuration with a valid login,
the serving host's `share_id` and `share_code`, and the same bonding setting.
Use an absolute path. The test forces relay, creates up to three sessions,
and closes the original peer after the first quarter of the echo payload.
It calls the controller once so an outer reconnect cannot mask an outage.

```sh
UULINK_POOL_LIVE_CONFIG="$PWD/controller-test.json" UULINK_POOL_LIVE_PORT=37903 \
  python3 build/quic/go.py test -v -count=1 -timeout 5m \
  -run '^TestLiveRelayPool$' ./cmd/uulink
```

For SCTP, set `network.bond_tcp` and `network.enable_quic` to `false` on
both hosts and restart the serving process. For automatic scaling, use QUIC
without bonding and add `UULINK_POOL_LIVE_MODE=elastic` to the controller
command. This run verifies a warm alternate, growth during parallel echoes,
idle retirement and renewed expansion while an existing socket stays open.
Stop the two test processes when finished. The tests never require an exposed
control API or a public echo service.

## Measurements on 2026-12-26

### Queue pressure and independent capacity

The same `TestWANPoolPressure` case was run twice against the unmodified
`f8cc6c6` implementation and twice against this change. Four emulated paths
each had a 40 ms base round trip. Two idle TCP connections occupied one path
and the other three each carried a sustained download. The client issued 120
short HTTP requests per run, each over a new connection. The table shows the
two individual P95 results in milliseconds and total delivered rates in Mbps.

| Egress model | Baseline P95 | Updated P95 | Baseline Mbps | Updated Mbps |
| --- | --- | --- | --- | --- |
| Independent 15 Mbps links | 52.0, 52.7 | 41.6, 41.3 | 42.50, 42.50 | 42.51, 42.49 |
| One shared 15 Mbps queue | 106.2, 105.0 | 51.2, 65.0 | 14.12, 13.90 | 13.36, 13.42 |

The shared queue traded some bulk throughput for latency. The separate
mixed-quality test assigned zero steady-state payload to the degraded path
in both runs.

`TestWANBondDelivery` verified 16 MiB on a single logical stream. Each link
was independently limited to 20 Mbps with 0.2% simulated packet loss. Three
consecutive runs at a 150 ms base RTT delivered 17.45–17.58 Mbps on one path
and 48.63–48.92 Mbps on four. Four paths with RTTs spanning 150–168 ms delivered
46.08–48.17 Mbps. One earlier four-link trial with the same configured RTT
on each path reached only 12.34 Mbps. Setup, loss recovery and packet ordering
can materially affect a short transfer.

### Real TURN traffic before the BBRv3 switch

The controller was an arm64 Mac and the server an x86-64 Linux host on a
different network. Each run used four ready relay sessions with QUIC and BBR
on both sides. The sequence was ordinary, bonded, bonded, ordinary. The
test downloaded 32 MiB, downloaded four 16 MiB bodies concurrently, uploaded
32 MiB, then downloaded another 16 MiB. Each downloaded MiB was checked
against the server's SHA-256 of the random source block. The server computed
a SHA-256 for the full random upload. Small HTTP requests ran on independent
connections during each phase.

| Mode | First download Mbps | Four downloads Mbps | Upload Mbps | Last download Mbps | Small request P90 during upload |
| --- | ---: | ---: | ---: | ---: | ---: |
| Ordinary | 106.90 | 187.55 | 62.55 | 95.25 | 183 ms |
| Bonded | 97.20 | 161.35 | 60.48 | 136.61 | 226 ms |
| Bonded | 82.13 | 138.36 | 62.74 | 122.24 | 215 ms |
| Ordinary | 116.67 | 214.41 | 59.91 | 156.85 | 205 ms |

All 576 MiB and 403 small requests completed in these four runs. The
parallel rate divides total bytes by the slowest concurrent request's
elapsed time. The first download and parallel downloads were both faster
in ordinary mode on this route. The relay allocations and network conditions
varied between runs. These measurements cannot predict a particular
deployment's throughput.

An earlier baseline run and a trial with an intermediate sender hit the
quic-go error `too many gaps in received data` on a 32 MiB upload. The
sender changes reduced startup pressure without increasing the receiver
limit. The final runs did not reproduce this failure. They cannot establish
that it is impossible.

### Fault injection on the same two hosts

The Linux side ran the built CLI and the Mac side ran the controller from
`TestLiveRelayPool` so the test could close exactly one peer. Both sides used
the production forwarding code. No fault controls were added to the product.

| Run | Observation |
| --- | --- |
| Three links with TCP bonding | The first 1 MiB exchange put more than 350 KiB of wire data in each direction on each link. The test then closed the primary after reading 1 MiB of a 4 MiB random echo. The same socket returned the complete matching SHA-256 and later completed a half-close. |
| Three links using SCTP | The test closed the primary at 256 KiB of a 1 MiB echo on a different, pinned slot. The original pinned socket completed with matching SHA-256. |
| UDP during both failures | Each test recorded one migration. Before and after the failure, the remote UDP target saw the same source address and port. |
| Control recovery | Both tests accepted a new connection before replenishment. The pool returned to three sessions after 19.5 seconds with bonding and 18.0 seconds with SCTP. These timings measure replacement, not service downtime. |
| Elastic pool | Reached two sessions at 19.0 seconds, grew to three under load at 36.3 seconds, returned to one after idle retirement at 106.4 seconds and grew to two again at 128.5 seconds. The same socket passed a random echo before and after renewed expansion. |

The local HTTP retry test closes the first selected WebRTC peer during channel
open. Two channel opens produced one POST at the target and an intact echo.
A separate test rejects a retry after a failed target write, since the peer may
already have processed the target. The live tests exercised controlled peer
closure. They do not measure the detection time of a silent network black hole.

### Downlink comparison with BBRv3

On 2026-12-26 the same two hosts ran eight fresh four-session TURN pools.
Both endpoints used the same build in each run. A used the previous local
BBR implementation on quic-go v0.61.0. B used quicquic-go v0.66.1 with
BBRv3. The order was A B B A, then B A A B. This compares the two full
transport implementations, including their different loss recovery logic.
TCP bonding was off. No live test disabled the pool's shared send budget.

After the four sessions were ready, the Mac downloaded 192 MiB from the
Linux host on slot 1. After 10.5 seconds idle it opened a new 64 MiB
download on that slot. Two batches of four concurrent 32 MiB downloads
followed, first with automatic scheduling and then with one per slot.
The client checked each MiB against the random source block's SHA-256.
All 4 GiB and all 797 small HTTP probes during the downloads passed.

Speeds below are payload Mbps. Each batch ends when its last download
finishes. The median describes the middle of four runs. The combined
rate divides all the bytes in that row by the sum of its transfer times,
so a slow run has more weight. Neither measure includes room setup or
planned pauses.

| Download | A median | B median | A combined | B combined |
| --- | ---: | ---: | ---: | ---: |
| First 192 MiB | 186.22 | 197.77 | 128.58 | 203.28 |
| 64 MiB after idle | 14.49 | 256.59 | 15.09 | 207.05 |
| Four downloads, automatic | 178.82 | 223.76 | 94.36 | 81.35 |
| Four downloads, one per slot | 198.22 | 219.59 | 99.52 | 176.00 |

The first 64 MiB of the initial transfer had median rates of 132.54
and 125.84 Mbps respectively. For the remaining 128 MiB they were
233.68 and 303.73 Mbps. The largest change was after idle. Three A
downloads took 30–60 seconds, while all four B downloads finished
within 4.3 seconds. The explicit pause exercises the old RTT probe
interval, so the mix overrepresents workloads with this idle pattern.

Automatic scheduling used two to four paths for bulk traffic. Each
version won two of the four adjacent comparisons. The slowest B batch
took 39.05 seconds. The sender reported a shared limit for 75 of 97
samples during that batch, with a median limit of 15.63 Mbps. The slowest
A batch took 28.99 seconds with no sampled limit. Small-request P95 across
all phases was 245 ms for A and 251 ms for B. The sample count depends
on transfer duration. Relay allocations, queueing and loss varied across
runs, so these data do not establish a consistent parallel speedup.

Across the complete 2 GiB per build, A spent 281.06 seconds downloading
and B spent 119.26 seconds. The four post-idle requests account for
131.91 seconds of the difference. Excluding this deliberately stressed
phase, combined throughput went from 108.32 to 138.05 Mbps.

### Local check of shared send budget recovery before tuning

To isolate the budget, a separate local variant of `TestWANPoolPressure`
raised the shared 40 ms RTT link from 15 to 100 Mbps after six seconds.
Three active downloads used BBRv3 in all four trials. Only the middle two
trials bypassed the shared send limit in a test overlay. Eighteen seconds
after the increase, the production runs delivered 26.78 and 27.15 Mbps
during the last second, versus 94.45 Mbps in both runs without the limit.
In the following 120 short requests per run, P95 was 41–42 ms with the
limit and 100–104 ms without it. The pool can delay recovery when more
capacity becomes available. Removing the limit also costs latency, and
this simulation cannot establish what capacity was available on TURN.

### Shared budget recovery after tuning

The checked-in recovery case keeps the budget enabled on both builds.
Both use BBRv3 and the same 40 ms RTT, with three existing TCP streams
on ordinary QUIC sessions. Each set of four runs used the order A B B A.
A used the preceding BBRv3 pool. B used the adaptive probes. The first
set preceded the split of ordinary and bonded byte counters. The second
included that split, used the production WebRTC settings and checked
that all three transfers stayed open. Bonding was off throughout.

| Measurement | A, first set | B, first set | A, repeat | B, repeat |
| --- | ---: | ---: | ---: | ---: |
| Steady 15 Mbps, forwarded Mbps | 13.41, 12.96 | 13.74, 13.66 | 12.93, 13.54 | 13.57, 13.31 |
| Steady 15 Mbps, P95 ms | 68.5, 106.6 | 59.2, 60.5 | 62.6, 52.8 | 59.0, 59.6 |
| Window 18 after 15 to 100 Mbps, forwarded Mbps | 25.09, 23.55 | 89.98, 88.42 | 29.57, 26.31 | 72.28, 90.74 |
| Following 120 requests, forwarded Mbps | 28.24, 26.46 | 90.58, 91.33 | 30.80, 18.77 | 77.11, 91.40 |
| Following 120 requests, P95 ms | 41.1, 42.5 | 55.1, 54.3 | 69.0, 72.7 | 86.6, 53.9 |

The updated pool reached 80 Mbps in window 6 or 7 in three of four
runs. The remaining run reached 72.28 Mbps with no active limit in
window 18. Host load was higher in the repeat, and an additional local
diagnostic overlapped part of its first baseline run. Faster recovery
can increase interactive latency as the link fills. The first set shows
a 12–14 ms P95 increase during the final 120 requests.

The final build repeated the recovery test after the SCTP work. It
delivered 84.06 Mbps in window 6 and 91.98 Mbps in window 18. During
the next 120 requests throughput was 90.66 Mbps and P95 was 54.27 ms.
The constant 15 Mbps shared queue delivered 13.60 Mbps with P95 of
55.69 ms. Three independent 15 Mbps paths delivered 41.34 Mbps with
P95 of 40.99 ms. The mixed-quality test attributed zero steady-state
payload to the degraded session.

The transport matrix also exercised a 2 Mbps return path at 150 Mbps
downstream. In a separate 32 MiB QUIC experiment, negotiating groups of
up to 16 packets per ACK increased four-stream throughput from 57.2 to
130.6 Mbps on that asymmetric link. The same setting on a symmetric
link with 0.5% loss reduced four-stream throughput from 116.1 to
50.9 Mbps. These were individual trials. The build keeps the library's
default ACK policy.

### Real TURN traffic after tuning the pool

The next eight runs used BBRv3 on both hosts throughout. A was the BBRv3
build from the previous comparison. B added faster budget recovery, expiry
of stale queue estimates and the other pool changes. Each run started a
fresh four-session relay pool without bonding. The order was A B B A,
then B A A B. Each phase used four simultaneous 32 MiB downloads, and the
client checked each MiB against the sender's SHA-256. The second phase
started after 10.5 seconds idle. The third followed a 1.5 second pause.
The same two hosts completed all 3 GiB and all 250 small HTTP probes.

| Phase | A median Mbps | B median Mbps | A combined Mbps | B combined Mbps | B faster in adjacent pairs |
| --- | ---: | ---: | ---: | ---: | ---: |
| First automatic batch | 184.25 | 193.13 | 161.31 | 195.88 | 4 of 4 |
| Automatic batch after idle | 198.46 | 240.56 | 181.15 | 240.08 | 4 of 4 |
| One download per slot | 254.88 | 246.83 | 244.20 | 244.25 | 1 of 4 |

The two automatic phases together transferred 1 GiB per build. The last
download in each batch determined its duration. The summed durations
were 50.33 and 39.82 seconds, or 170.66 and 215.74 Mbps. The median batch
rate changed from 188.69 to 215.70 Mbps. Small requests on new connections
every 500 ms had P95 of 299 ms in A (99 requests) and 210 ms in B (80).
Including the pinned phase, the combined rate was 189.70 and 224.47 Mbps.

Before one A batch after idle, the receiver still reported 13–31 ms of
queue delay on the four paths. One path carried less than 2 MiB and
another carried about 65.5 MiB. In another A batch the sender reported
a limit in 16 of 19 samples with a median of 140.34 Mbps. In all four B
batches after idle the last samples before the downloads showed zero
queue delay, and each path carried about 32.8 MiB including overhead.
These observations were sampled roughly every 400 ms.

The two automatic phases in each pool share the same relay allocations.
There are four independent pairs of runs at most. Changing routes and
individual slow transfers can move the combined rates substantially.
The pinned median fell by 3.2% and the pinned combined rate was nearly
unchanged. This test cannot establish a relay bandwidth ceiling.

### Native SCTP before the reordering fixes

Both uulink hosts then forced SCTP, with four TURN sessions ready and
one 16 MiB download on slot 1 before and after a 10.5 second pause. The
order was again A B B A, then B A A B. All 256 MiB and 59 probes passed.
This exercises the native SCTP fallback. The official client was not
part of the test.

| Download | A median Mbps | B median Mbps | A combined Mbps | B combined Mbps |
| --- | ---: | ---: | ---: | ---: |
| First | 65.88 | 66.22 | 65.11 | 50.56 |
| After idle | 88.62 | 107.40 | 84.98 | 100.80 |

Each row favored B in three of four pairs. One first download in B took
4.76 seconds at 28.22 Mbps. The sender byte counter barely moved for
over a second with the pool budget inactive. The first four runs did
not capture the SCTP windows, so the cause of this pause is unknown.
Across both phases B delivered 67.35 Mbps versus 73.73 Mbps for A.
Small request P95 rose from 174 to 260 ms. The gain after idle does
not establish a general SCTP speedup.

In a separate fault test the primary relay closed after the first MiB
of a 4 MiB bonded transfer. The original socket passed the full digest
check and TCP half-close. The surviving SCTP slot passed a 1 MiB echo
while the primary closed. In both tests the UDP association moved once
and retained the source port seen at the target. Both accepted new TCP
traffic before the third path rejoined. Replacement took 20.0 seconds
with bonding and 21.1 seconds with SCTP. An elastic pool reached two,
three, one and two sessions at 21.4, 38.2, 108.1 and 128.1 seconds.

### SCTP reordering

In a deterministic Pion test, three SACKs reporting the same single
out-of-order chunk used to produce three miss indications. The sender
now counts one. Three newly acknowledged higher sequence numbers still
trigger fast retransmit. A second test verifies that RACK keeps its
reordering allowance when T3 is armed and suppresses it during timeout
recovery if reordering has never been observed.

An isolated transport experiment used 4 MiB receive buffers on each
endpoint, 160 ms RTT and 150 Mbps in each direction. The emulator advanced
1% of packets by 10 ms with no deliberate loss. Each host ran both
endpoints locally. Each trial checked an 8 MiB single-stream body and
four simultaneous 2 MiB bodies. The starting build already included the
idle restart and loss window changes. The updated configuration also
used the two SACK and timer corrections above and tracked 1,024 DTLS
records for duplicate detection.

| Emulator host | Single before Mbps | Single after Mbps | Four before Mbps | Four after Mbps |
| --- | ---: | ---: | ---: | ---: |
| macOS arm64 | 9.1, 10.3 | 28.2 | 6.3, 7.6 | 42.4 |
| Linux amd64 | 6.1 | 24.7 | 3.4 | 44.6 |

The Linux diagnostic with the larger DTLS window alone delivered 5.5
Mbps on four streams. Correcting the SACK and timer handling with
the original DTLS window delivered 29.1 Mbps. A separate Linux sweep
included clean, lossy, reordered and combined profiles. Across all
five profiles the DTLS duplicate or out-of-window log count fell from
2,121 to 165 to zero with windows of 64, 512 and 1,024 records. The
log cannot distinguish duplicates from late arrivals. These short
diagnostics isolate mechanisms and do not estimate Internet throughput.

The regular `TestWANTransportMatrix` then compared the unmodified
BBRv3 baseline and final builds on macOS with its usual 16 MiB buffers.
Each row gives the two four-stream results in Mbps. Both binaries used
the production WebRTC settings for their respective builds.

| 160 ms RTT, 150 Mbps | Baseline | Updated |
| --- | ---: | ---: |
| No impairment | 102.8, 102.9 | 102.8, 102.8 |
| 0.5% random loss | 82.7, 72.6 | 82.7, 69.1 |
| 1% reordering | 4.0, 5.8 | 44.2, 45.3 |

The gain was specific to reordering. The same experiment with
reordering delivered 10.2 and 8.1 Mbps on one stream before the
changes, and 26.3 and 28.0 Mbps afterwards.

### Two-host checks after the reordering fixes

The SCTP comparison repeated the eight-run sequence with the
original BBRv3 baseline and the updated sender and receiver. Each download
was 16 MiB. All 256 MiB and 51 small requests passed. Neither endpoint
used TCP bonding in this comparison.

| Download | Baseline combined Mbps | Updated combined Mbps | Updated faster in adjacent pairs |
| --- | ---: | ---: | ---: |
| First | 68.23 | 71.96 | 4 of 4 |
| After 10.5 seconds idle | 106.18 | 86.11 | 1 of 4 |
| Both phases | 83.08 | 78.40 | 5 of 8 |

The long pause from the intermediate test did not recur. The updated
build took 13.70 seconds to transfer 128 MiB versus 12.92 seconds
for the baseline. Combined throughput fell by 5.6%. Small request
P95 was 174 ms versus 176 ms. During the post-idle downloads the
sender reported no remaining receive window credit in 4 of 14
updated samples and 0 of 13 baseline samples.

To check whether the slower resume persisted, four more pools ran in
A B B A order. Each pool carried four 16 MiB downloads on slot 1 with
10.5 seconds between each pair of transfers. All 48 probes passed.
Across those runs the baseline delivered 81.60 Mbps and the updated
build 86.59 Mbps (+6.1%). Both builds had occasional slow resumptions
and zero window credit. Across the two 16 MiB studies each build
transferred 256 MiB, taking 26.084 seconds for the baseline and
26.095 seconds for the update. These samples show no consistent
gain in ordinary SCTP throughput.

A separate A B B A comparison used the updated binaries throughout.
Only the receiving end's `sctp_receive_buffer_bytes` changed, from the
default 4 MiB to 8 MiB. Each body was 32 MiB. The first downloads went
from 92.55 to 97.70 Mbps combined. After idle the rate went from 125.48
to 119.25 Mbps. Overall the difference was 106.53 versus 107.41 Mbps.
All 39 small requests passed. Neither configuration reproduced zero
window credit in these samples. The default remains 4 MiB.

A separate check of the same final binaries ran all three 128 MiB
QUIC phases once. The first and second automatic batches delivered
212.35 and 266.19 Mbps. The pinned batch delivered 279.59 Mbps.
All 26 small requests passed with pooled P95 of 235 ms. The Linux
sender's UDP socket drop counters stayed at zero during this check and
the eight SCTP trials. Sampling cannot rule out loss elsewhere.

After those trials both fault tests passed again. The bonded socket
completed its 4 MiB echo and half-close. The SCTP socket on the
surviving pinned slot completed its 1 MiB echo. Each UDP association
moved once and the target saw the same source port. The third session
rejoined after 20.26 seconds with bonding and 21.75 seconds with SCTP.
In both cases a new connection had already completed a 128 KiB echo.

The macOS host rejected local UDP sends above its datagram limit.
Both UDP mapping tests also ran on Linux amd64 with the final build.
The Linux tests included all sizes through 60,000 bytes and verified
the returned bytes, expiry, migration and fallback after path loss.
