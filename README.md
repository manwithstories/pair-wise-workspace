# mediascan

Terminal tooling for an edge media relay: it scans locally generated MP4
transport samples for structural damage and keyframe-interval anomalies,
decodes cross-track timed metadata (emsg, SEI, ID3, subtitles, chapters)
onto an exact rational timeline, streams samples through a bounded buffer
under loss/reorder, and proves that repeated runs are reproducible.

Everything is self-contained. No sample file, network service or external
asset is read: fixtures are generated from code and a seed.

## Requirements

- Go 1.25.6
- github.com/abema/go-mp4 v1.7.4 (fetched by `go mod tidy`)

## Build and test

```sh
go mod tidy
go build ./...
go test ./...
```

## Demo

```sh
go run ./cmd/mediascan demo --seed 42 --loss 0.01 \
    --slow-consumer-ms 8 --buffer-bytes 65536
```

The report includes the acceptance keys:

| key | meaning | bound on the clean demo |
| --- | --- | --- |
| `av_sync_p95_ms` | p95 audio/video error | ≤ 40 |
| `packet_recovery_rate` | recovered / dropped primaries | ≥ 95 % |
| `pipeline_p95_ms` | p95 per-unit pipeline latency | ≤ 2000 |
| `peak_buffer_bytes` | peak in-flight bytes | ≤ `--buffer-bytes` |
| `corrupt_ranges` | error-severity byte ranges | empty on a clean run |
| `index_reused` | index lifecycle outcome | `absent` / `reused` / `rejected` / `rebuilt` |

Truncation demo — the cut offset and the affected track are reported:

```sh
go run ./cmd/mediascan demo --seed 42 --truncate-at 4096
```

Index reuse — persist, reuse, then change the input and watch the index be
rejected and rebuilt:

```sh
go run ./cmd/mediascan demo --seed 42 --index-out out.idx
go run ./cmd/mediascan demo --seed 42 --index-in  out.idx   # reused
go run ./cmd/mediascan demo --seed  7 --index-in  out.idx   # rejected
```

Other demo switches: `--reorder`, `--duplicates`, `--large-box`,
`--duration-seconds`, `--json`. Scan an existing local file with
`go run ./cmd/mediascan scan <file>`.

### Exit codes

- `0` — processing completed.
- `2` — input damaged but diagnostics were produced.
- `1` — bad parameters or execution failure.

## Design

- **Time is exact.** `internal/clock` carries time as ticks plus a rate;
  conversions report whether the division was lossless and never use a
  float as an authoritative value. `internal/metrics` computes percentiles
  on sorted integers.
- **One fault model.** `internal/fault` gives every diagnostic a kind,
  track, handler, half-open byte range and rational time position, and
  merges error ranges into sorted, non-overlapping corrupt ranges.
- **Digest-bound index.** `internal/scan` binds the index to the input
  SHA-256, a schema version and a body checksum, so a changed input, a
  truncated index file or a newer schema is rejected rather than misread.
- **Bounded streaming.** `internal/stream` takes window credit before each
  fetch and releases it only after the sink returns, so a slow consumer
  eventually blocks the fetcher and peak buffering can never exceed
  `buffer-bytes`. Missing primaries recover from redundant copies; units
  absent from every copy become located gap faults; `ResumeFrom` continues
  at the last confirmed unit without redelivering anything.

Each subsystem has its own `*_test.go`. Performance figures are meaningful
only on the machine that produced them; do not compare across hardware.
