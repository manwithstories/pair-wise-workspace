# archivist

Restores decades of archival timed metadata (WebVTT/SRT subtitles, ID3, ISO BMFF
`emsg`, H.264/H.265 SEI user-data messages) onto multi-bitrate HLS assets and
emits an auditable fragment list.

All times are integer ticks on a 90 kHz rational base. No audio or video is
decoded or re-encoded; only metadata and manifests are processed. Everything
runs locally with the Go standard library plus `github.com/Eyevinn/hls-m3u8`.

## Commands

```
archivist fixture --out DIR --seed 37 --damage all
archivist ingest  --input DIR --work DIR [--chunk-events 256] [--strict] [--interrupt-after N]
archivist resume  --input DIR --work DIR
archivist verify  --work DIR --against DIR
```

Exit codes: `0` complete (even with located bad records), `75` interrupted by
`--interrupt-after`, `2` unrecoverable input or bad parameters.

## Design

- `internal/clock` — integer rational tick time base; rejects overflow,
  malformed conversions and backwards timestamps.
- `internal/diag` — one diagnostic type carrying track, source file, first bad
  byte offset, half-open time range and a recoverability flag.
- `internal/ingest` — byte-oriented WebVTT/SRT, ID3, emsg and SEI parsers that
  record the first bad byte and continue past recoverable records.
- `internal/index` — chunked, checksummed index. Only a chunk whose body and
  checksum are durable and recorded by an atomically renamed checkpoint is
  recoverable; half-written chunks roll back, stale indexes rebuild from source.
- `internal/align` — canonical integer segment boundaries shared by every
  representation, half-open event attribution and HLS manifest/audit emission.
- `internal/pipeline` — orchestration, resume accounting and artifact
  verification.

## Acceptance demonstration

```
go mod tidy
go test ./...
work="$(mktemp -d)"
go build -o "$work/archivist" ./cmd/archivist
"$work/archivist" fixture --out "$work/in" --seed 37 --damage all
set +e
"$work/archivist" ingest --input "$work/in" --work "$work/resumed" --chunk-events 256 --interrupt-after 2
rc=$?
set -e
test "$rc" -eq 75
"$work/archivist" resume --input "$work/in" --work "$work/resumed"
"$work/archivist" ingest --input "$work/in" --work "$work/clean" --chunk-events 256
"$work/archivist" verify --work "$work/resumed" --against "$work/clean"
```

The fixed fixture yields three representations, 36 media fragments, four
located bad inputs, zero admitted bytes from damaged regions, zero boundary
deviation between representations, and identical artifact digests for resumed
and clean runs.
