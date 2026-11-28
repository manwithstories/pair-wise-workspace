#!/bin/sh
# Acceptance walkthrough. Builds the binary, runs the clean path, the
# interrupt/resume path, verify, and the damaged path.
set -u

ROOT=${TMPDIR:-/tmp}/metaflow-accept
BIN=$ROOT/metaflow
mkdir -p "$ROOT"

lingering=$(find "$ROOT" -maxdepth 1 -name 'mf-*' -print 2>/dev/null)
if [ -n "$lingering" ]; then
	rm -rf "$ROOT"/mf-clean "$ROOT"/mf-full "$ROOT"/mf-resume "$ROOT"/mf-bad "$ROOT"/mf-bad-out
fi

go build -o "$BIN" ./cmd/metaflow || exit 1

"$BIN" fixture --seed 73 --out "$ROOT/mf-clean" || exit 1

"$BIN" run --manifest "$ROOT/mf-clean/manifest.json" --work "$ROOT/mf-full" \
	--queue 8 --max-memory-mib 64
full_status=$?

"$BIN" run --manifest "$ROOT/mf-clean/manifest.json" --work "$ROOT/mf-resume" \
	--queue 8 --interrupt-after-page 2
interrupt_status=$?

"$BIN" run --manifest "$ROOT/mf-clean/manifest.json" --work "$ROOT/mf-resume" \
	--queue 8 --resume
resume_status=$?

"$BIN" verify --left "$ROOT/mf-full" --right "$ROOT/mf-resume"
verify_status=$?

"$BIN" fixture --seed 73 --out "$ROOT/mf-bad" --damage sei-length --at 4096
"$BIN" run --manifest "$ROOT/mf-bad/manifest.json" --work "$ROOT/mf-bad-out"
bad_status=$?

echo
echo "full=$full_status (want 0) interrupt=$interrupt_status (want 75)"
echo "resume=$resume_status (want 0) verify=$verify_status (want 0)"
echo "bad=$bad_status (want 2)"
