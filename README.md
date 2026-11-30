# archivectl

`archivectl` repairs and re-segments synthesized RTP/RTCP archives that model
long-term media storage. It is a terminal-only tool: every action is selected by
a subcommand and all results are printed as `key=value` lines a reviewer can
check against the manifest.

Input is RTPF v1: a five byte magic (`RTPF\x01`) followed by records of a
`uint64` receive sequence, a `uint32` length and the raw RTP or RTCP packet. All
inputs are generated locally by `archivectl synth`; no external media or network
services are used.

## Requirements

- Go 1.25.6 (`go.mod` pins the `go` directive to 1.25.6)
- FFmpeg n9.0 shared libraries discovered by `pkg-config`
  (`brew install ffmpeg pkg-config`)
- `github.com/asticode/go-astiav v0.43.0`

```
GOTOOLCHAIN=go1.25.6 go mod tidy
GOTOOLCHAIN=go1.25.6 go build -o /tmp/archivectl ./cmd/archivectl
GOTOOLCHAIN=go1.25.6 go test ./...
```

## Commands

```
/tmp/archivectl synth --case normal --out /tmp/archive/normal.rtpf --duration 120s
/tmp/archivectl run   --input /tmp/archive/normal.rtpf --out /tmp/archive/out \
                      --target-bitrate 1200000 --queue 8
/tmp/archivectl verify --manifest /tmp/archive/out/manifest.json

/tmp/archivectl synth --case damaged --out /tmp/archive/damaged.rtpf \
                      --drop 17 --reorder 9 --duplicate 5 --truncate-tail 13
/tmp/archivectl run   --input /tmp/archive/damaged.rtpf --out /tmp/archive/damaged-out \
                      --target-bitrate 1200000 --queue 8

/tmp/archivectl run   --input /tmp/archive/normal.rtpf --out /tmp/archive/resume-out \
                      --target-bitrate 1200000 --stop-after-segment 2
/tmp/archivectl run   --input /tmp/archive/normal.rtpf --out /tmp/archive/resume-out \
                      --target-bitrate 1200000 --resume
```

Exit codes: `0` complete, `2` unrecoverable input, `75` paused at a checkpoint,
`1` internal error.

## Pipeline

`run` runs two bounded stages on goroutines and a consumer on the calling
goroutine, all connected by channels of the configured `--queue` capacity
(1..64). A slow consumer blocks the channel send, which blocks the reader, so
backpressure propagates instead of buffering the archive.

1. **Read, reorder, classify** (`internal/rtpf`): parse framing, validate each
   RTP/RTCP header, reorder per stream within `--reorder-window`, collapse
   duplicates, and report late, dropped, duplicate and truncated records as
   classified faults with the original receive sequence.
2. **Clock and depacketize** (`internal/clock`, `internal/rtp`): unwrap 32-bit
   RTP timestamps, anchor streams to RTCP sender reports on one microsecond
   timeline, mark regions without a report as uncertain, and reassemble H.264
   (single NAL, STAP-A, FU-A) and Opus access units.
3. **Decode, segment, analyze, encode** (`internal/transcode`,
   `internal/segment`, `internal/silence`): decode to pictures and PCM, cut on
   keyframes within the 2 to 10 second range, detect silence by RMS threshold
   and minimum duration (missing audio counts as unknown, never silence),
   re-encode each segment to Matroska with H.264 and Opus, and fingerprint it
   from canonical audio windows and downsampled keyframe pixels.
4. **Deduplicate, checkpoint, manifest** (`internal/fingerprint`,
   `internal/checkpoint`, `internal/manifest`): keep one artifact per identical
   fingerprint under the same parameters while recording every source range,
   then advance the checkpoint only after the segment file and manifest are
   atomically on disk.

## Faults

Recoverable faults (corrupt header, truncated tail, dropped, late and duplicate
packets, missing sender report, decode damage) are counted, sampled and written
to the manifest; processing continues. Unrecoverable faults (illegal length,
disk full, unreadable input, checkpoint mismatch) stop the run at the latest
valid checkpoint. Missing sender reports mark the affected region uncertain
rather than inventing a precise time.

## Checkpoints and resume

`manifest.json` and `checkpoint.json` are written through a synced temporary
file and rename. The checkpoint records the input digest, parameter digest,
packet-order boundary, committed segment products and output checksums. A
resumed run rebuilds the manifest from the committed products, skips those
segments without rewriting them, and produces a byte-identical manifest to an
uninterrupted run.

## Layout

```
cmd/archivectl        command entry point
internal/model        fault taxonomy, exit codes
internal/rtpf         RTPF framing, reader, reorder buffer
internal/rtp          H.264 / Opus depacketizers
internal/clock        unified RTP/RTCP timeline
internal/media        shared element and segment types
internal/transcode    astiav decode and Matroska re-encode
internal/segment      keyframe segment cutter
internal/silence      RMS silence detector
internal/fingerprint  content fingerprints and deduplication
internal/checkpoint   atomic checkpoint store
internal/manifest     atomic manifest writer
internal/fixture      RTPF synthesizer
internal/pipeline     bounded channel orchestration
```
