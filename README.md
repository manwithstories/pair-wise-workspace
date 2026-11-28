# relay — edge PCM relay acceptance harness

Pure-local, standard-library Go pipeline that decodes PCM WAV, normalizes it
onto a shared 48 kHz clock, fans it out into three independently recoverable
representation layers, perturbs each layer over a deterministic in-process
link, and recovers and verifies every layer on the receiving side.

## Verify

```
go mod tidy
go build ./...
go test ./...
go run ./cmd/relay verify --seed 731 --chunks 4096 --fault-profile all \
    --manifest "$TMPDIR/relay-segments.tsv"
```

Expected output (exit code 0):

```
clean roundtrip_rate=1.0000 keyframe_index_hit=1.0000 segment_hash_match=1.0000 segments=4096
recover fec_recovered=231 boundary_mismatch=0 anchors=4096
damaged rejected=3 truncated=1 bad_align=1 clock_regression=1
```

The manifest holds one row per 100 ms segment: layer, segment number, relay
frame start, frame count, bit depth, and the first 64 bits of the segment's
SHA-256 as 16 hex digits. Repeated runs with the same seed produce identical
manifests.

Exit codes: `0` all metrics meet the bar, `2` bad argument / unsupported
format / unsafe output path, `3` a boundary, hash, clock or recovery
invariant failed.

Other commands:

```
relay generate --seed N --chunks N --rate HZ --bits 16|24|32 --channels N --out PATH
relay damage   --seed N --out-dir DIR
```

## Layout

| Package | Role |
| --- | --- |
| `internal/clock` | Shared 48 kHz clock, exact integer rate mapping, monotonic check |
| `internal/fault` | Cross-module error model with stable codes and exit classes |
| `internal/wavio` | Strict RIFF validation and integer PCM decode with located errors |
| `internal/normalize` | Streaming polyphase resampler, layout mapping, loudness/peak |
| `internal/fanout` | Three bitrate layers with per-layer XOR parity groups |
| `internal/link` | Deterministic duplicate / reorder / burst-loss / bandwidth simulation |
| `internal/fanin` | Independent per-layer recovery and contiguous joining |
| `internal/index` | 100 ms keyframe anchors with cross-layer boundary checks |
| `internal/proof` | Per-segment evidence hashing and the safe manifest writer |
| `internal/fixture` | Seeded WAV generation and damaged-input scenarios |
| `internal/pipeline` | End-to-end orchestration and metric computation |
| `cmd/relay` | Terminal acceptance adapter |

## Design notes

- **One clock, integer math.** Every stage maps source frames to relay frames
  with `n*48000/rate` floor rounding on cumulative counts, so chained stages
  agree on every boundary without floating point.
- **Segments are intervals, not packets.** A segment is one 100 ms keyframe
  window assembled from all of a layer's packets in that window, so the segment
  count is independent of bit depth and packetization.
- **FEC is local.** Each layer groups four data packets and one XOR parity
  packet; a single loss per group is rebuilt from that group alone. A hole that
  parity cannot repair becomes an explicit silence block sized by the clock, and
  its segment hash then diverges from the sender's — the evidence check is live,
  not vacuous.
- **Timestamps never move.** Bandwidth changes take effect only at the next
  anchor; reordering delays delivery or is reported as a hole, but a delivered
  packet always keeps its original relay frame.
- **Bounded buffering.** The link counts queued media frames against a two
  second cap and raises a `backpressure` fault rather than buffering without
  limit.
