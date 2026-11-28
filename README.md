# archivectl

`archivectl` restores multi-track PCM/WAV preservation sets from several
partial copies and publishes a traceable master plus a clip manifest, entirely
on the local machine and through the terminal.

It is built for the case where the copies disagree. A copy may be truncated, a
block may fail its checksum, and metadata claims may contradict each other.
Every artifact the tool emits can be traced back to the exact copy and byte
range it came from, and a run either publishes a fully verified deliverable or
refuses and leaves the originals untouched.

## Requirements

- Go 1.25.6 (the `go.mod` pins `go 1.25.6` / `toolchain go1.25.6`)
- `github.com/go-audio/wav v1.1.0`, vendored under `vendor/`

No network, services, GUI, browser, camera or microphone are involved.

## Quick start

```
go mod tidy && go mod vendor
go build ./...
go test ./...

go run ./cmd/archivectl fixtures --out /tmp/wav-fixtures
go run ./cmd/archivectl restore \
    --input /tmp/wav-fixtures/clean --out /tmp/wav-out/clean --profile pcm48-24-4
```

To observe the documented exit codes use a built binary; `go run` collapses any
non-zero program exit to 1:

```
go build -o /tmp/archivectl ./cmd/archivectl

/tmp/archivectl restore --input /tmp/wav-fixtures/damaged \
    --out /tmp/wav-out/damaged --profile pcm48-24-4 --stop-after prepared
echo $?                       # 75  (simulated interruption)
/tmp/archivectl resume --out /tmp/wav-out/damaged
/tmp/archivectl verify --out /tmp/wav-out/damaged
shasum -a 256 /tmp/wav-out/damaged/master.wav
```

`sh scripts/demo.sh` runs the whole acceptance path, including the two
rejection fixtures and a determinism check, and assigns every step its expected
exit code.

## Subcommands

| command | purpose |
| --- | --- |
| `fixtures --out DIR` | generate the deterministic sample preservation sets |
| `restore --input DIR\|manifest --out DIR --profile P [--policy manifest\|primary] [--chunk-size FRAMES] [--stop-after prepared]` | scan, recover, reconcile, normalize, analyze and stage a deliverable, then publish it atomically (or stop after the prepared stage) |
| `resume --out DIR` | promote a receipted but unpublished staged deliverable, re-verifying every staged hash first |
| `verify --out DIR` | re-derive master hash, container shape, metrics and timeline bound from disk |

Profiles: `pcm48-24-4` (48000 Hz, 24-bit, 4-channel quad) and `pcm48-16-2`
(48000 Hz, 16-bit, 2-channel stereo). A profile only applies to a source whose
layout matches its channel count; the tool refuses to downmix or upmix rather
than drop or invent channels, so the quad fixtures are restored only with
`pcm48-24-4`.

## Exit codes

| code | meaning |
| --- | --- |
| 0 | success |
| 2 | malformed input (container, manifest, or bad request) |
| 3 | unresolved conflict (unrecoverable block, conflicting copies, unmappable layout) |
| 4 | verification mismatch |
| 75 | simulated interruption |

The codes come only from the typed error in `internal/fault`, never from
matching message text.

## Architecture

```
cmd/archivectl/main.go      terminal entry point and subcommand dispatch
internal/fault              typed errors carrying stage, copy and byte offset
internal/riff/scan.go       strict bounded RIFF chunk validation
internal/clock/timeline.go  the single source-frame timeline (exact rational)
internal/catalog/manifest.go  untrusted manifest loading and invariants
internal/recover/blocks.go  checksum-verified block recovery
internal/metadata/reconcile.go  channel layout + iXML colour reconciliation
internal/normalize/pcm.go   resample, map channels, quantize, count clipping
internal/analyze/segments.go  threshold+hysteresis segments, silence, fingerprints
internal/journal/wal.go     append-only write-ahead log
internal/commit/atomic.go   staging directory, atomic rename, receipts
internal/report/metrics.go  quality/bitrate metrics and the delivered manifest
internal/fixture/generate.go  deterministic sample generation
```

Data flow: WAV scan and manifest load → one sample clock → copy recovery and
metadata reconciliation → normalization and analysis → WAL and atomic commit.
Recovery and analysis share the same source frame numbering and the same
byte-offset error model.

### Guarantees and how they are enforced

- **Bounded parsing.** 16/24/32-bit PCM at 1–8 channels. A bad chunk length,
  frame alignment or sample rate is rejected with the raw byte offset of the
  offending construct. Files and manifests are read under explicit size caps.
- **Block-authoritative recovery.** Each block's SHA-256 is checked against the
  manifest for the copy that supplies it. Only verifying blocks fill the
  canonical buffer; a copy whose whole-file hash differs only because it was
  truncated still contributes the blocks it fully contains. Divergent verified
  copies are a conflict; uncovered blocks are unrecoverable. Either way the run
  fails without writing to the source or the deliverable.
- **One timeline.** Timing is the integer source sample index. Microsecond
  timestamps are derived with one rounding step, and 44.1/48 kHz conversion is
  exact rational arithmetic, so adjacent ranges never gain gaps or overlaps and
  `manifest_error_us` is exactly 0 for an exact mapping.
- **No silent reordering.** A channel layout is used only when it names every
  channel exactly once and maps onto the target. Unknown, incomplete or
  duplicated layouts are refused.
- **Colours stay metadata.** iXML picture colour tags and manifest colour
  claims are reconciled in their own namespace. Conflicts keep every original
  value and are resolved by `--policy`; a colour label is never turned into a
  channel role.
- **Deterministic output.** Identical input produces a byte-identical
  `master.wav` and `manifest.json`.
- **Traceable commit.** Every producing stage is journalled as `prepared`
  before its artifact exists and `committed` once its hash is known. The
  deliverable is built in a staging directory and promoted with a single
  rename; the journal travels with it.

## The delivered manifest

`manifest.json` in a published directory records the profile, master hash and
byte size, the quality metrics, the ordered segment list with source- and
master-frame bounds, silence ranges, reconciled colours, per-block provenance
and every resolved conflict with all original values.

## Fixtures

`fixtures` writes four sets under the output directory:

- **clean** — primary and backup agree; nothing to recover.
- **damaged** — the primary is truncated at 234000 of 240000 frames; the tail's
  6000 frames come from the backup. The copies' layout and colour claims
  conflict and resolve by policy.
- **unrecoverable** — one block fails its checksum and no backup covers it;
  restore fails with exit 3 and names the block and byte offset.
- **invalid** — the fmt chunk's block alignment is inconsistent; the strict
  scan rejects it with exit 2 and the byte offset of the fmt chunk.

## Typical success summary

```
target_bps=4608000 actual_bps=4608000 bitrate_delta_pct=0.00
clip_frames=0 recovered_frames=6000 manifest_error_us=0
```
