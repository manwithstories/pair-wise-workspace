# metaflow

Metadata timing and indexing kernel for remote production teams. It ingests
subtitles, chapter markers, ID3, `emsg` and H.264 SEI metadata whose source
clocks drift from the program timeline, repairs each event time against
strictly increasing anchors, and publishes a randomly accessible,
provenance-bearing index.

The kernel does not process RTP or audio/video frame indexes.

## Build

```
go mod download && go mod tidy && go build ./... && go test ./...
go build -o /tmp/metaflow ./cmd/metaflow
```

Go 1.25.6, standard library plus `github.com/abema/go-mp4 v1.4.1` for `emsg`.

## Accept

```
/tmp/metaflow fixture --seed 73 --out /tmp/mf-clean
/tmp/metaflow run --manifest /tmp/mf-clean/manifest.json --work /tmp/mf-full --queue 8 --max-memory-mib 64
/tmp/metaflow run --manifest /tmp/mf-clean/manifest.json --work /tmp/mf-resume --queue 8 --interrupt-after-page 2
/tmp/metaflow run --manifest /tmp/mf-clean/manifest.json --work /tmp/mf-resume --queue 8 --resume
/tmp/metaflow verify --left /tmp/mf-full --right /tmp/mf-resume
/tmp/metaflow fixture --seed 73 --out /tmp/mf-bad --damage sei-length --at 4096
/tmp/metaflow run --manifest /tmp/mf-bad/manifest.json --work /tmp/mf-bad-out
```

Expected:

| command | key output |
| --- | --- |
| full run | `events=12000 indexed=12000 memory_peak_mib<=64 output_sha256=<64 hex>` |
| interrupt | exit code `75` |
| resume | `resume_ms=... sha256_match=true` |
| verify | `sha256_match=true` |
| damaged run | `fault_offset_error_bytes=0`, `track_id=5`, `source_offset=4096`, exit `2` |

Exit codes: `0` success, `2` invalid manifest/input or rejected track,
`3` checkpoint digest mismatch, `75` interrupted.

## Pipeline

```
manifest -> per-track parse -> per-track calibrate -> sorted reorder window
         -> k-way merge (global canonical order) -> 256-event index pages
```

* All modules share `model.MediaTime` (nanoseconds) and `model.MediaError`
  (track, stage, byte offset, affected time).
* Tick conversion uses integer rational arithmetic; anchors are interpolated
  only, never extrapolated, and a correction beyond five seconds rejects the
  track before anything is published.
* Pages hold 256 events sorted by corrected time, track ID, source offset and
  sequence, so page bytes depend only on input content.
* A slow index write blocks page commit, which blocks the merge stage, which
  blocks the bounded reorder windows, which blocks the parsers.
* Checkpoints bind the manifest and every input SHA-256. A page is fsynced
  before the checkpoint advances; a crash replays unconfirmed pages and drops
  already confirmed events by source offset.
* Each event carries the source digest, byte range, anchor segment and applied
  correction, written to `provenance.log` and the published
  `provenance.json`.

## Commands

* `fixture --seed N --out DIR [--damage MODE --at OFF]` — generate the sample
  corpus in code. Damage modes: `sei-length`, `vtt-truncate`,
  `emsg-overflow`, `anchor-regress`.
* `run --manifest F --work D [--queue N] [--max-memory-mib N]
  [--interrupt-after-page N] [--resume]`
* `verify --left D --right D` — recompute both digests and run randomized
  range queries against a full scan.
* `query --work D --at NS` / `--from NS --to NS` — return events with their
  source offsets.

## Work directory

```
checkpoint.json     manifest + input digests, confirmed pages, rolling digest
pages/000000.pages  CRC-protected 256-event pages
entries.bin         sparse page directory (first/last time per page)
provenance.log      per-event provenance, append-only
provenance.json     published provenance chain
```
