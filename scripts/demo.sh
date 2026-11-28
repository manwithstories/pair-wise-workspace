#!/bin/sh
# demo.sh - end-to-end acceptance run for archivectl.
#
# Builds a local binary (so the documented exit codes 75/3/2/4 are observable;
# `go run` collapses every non-zero program exit to 1), generates the sample
# preservation sets under /tmp, restores the clean set, exercises the
# interrupted restore of the damaged set through resume and verify, and shows
# the two rejection fixtures.  Prints the stable master hash for the damaged
# deliverable so two runs can be compared.
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
BIN=${TMPDIR:-/tmp}/archivectl-demo
FIX=${TMPDIR:-/tmp}/wav-fixtures
OUT=${TMPDIR:-/tmp}/wav-out

cd "$ROOT"
echo "== build =="
go build -o "$BIN" ./cmd/archivectl

echo "== fixtures =="
"$BIN" fixtures --out "$FIX"

echo "== restore clean (profile pcm48-24-4) =="
"$BIN" restore --input "$FIX/clean" --out "$OUT/clean" --profile pcm48-24-4

echo "== restore damaged, interrupted after prepared (expect exit 75) =="
set +e
"$BIN" restore --input "$FIX/damaged" --out "$OUT/damaged" \
    --profile pcm48-24-4 --stop-after prepared
code=$?
set -e
echo "restore exit code: $code"
[ "$code" -eq 75 ] || { echo "expected 75, got $code"; exit 1; }

echo "== resume =="
"$BIN" resume --out "$OUT/damaged"

echo "== verify damaged =="
"$BIN" verify --out "$OUT/damaged"
shasum -a 256 "$OUT/damaged/master.wav"

echo "== rejection: unrecoverable block (expect exit 3) =="
set +e
"$BIN" restore --input "$FIX/unrecoverable" --out "$OUT/unrecoverable" --profile pcm48-24-4
code=$?
set -e
echo "restore exit code: $code"
[ "$code" -eq 3 ] || { echo "expected 3, got $code"; exit 1; }

echo "== rejection: malformed container (expect exit 2) =="
set +e
"$BIN" restore --input "$FIX/invalid" --out "$OUT/invalid" --profile pcm48-24-4
code=$?
set -e
echo "restore exit code: $code"
[ "$code" -eq 2 ] || { echo "expected 2, got $code"; exit 1; }

echo "== determinism: second clean restore must match =="
"$BIN" restore --input "$FIX/clean" --out "$OUT/clean2" --profile pcm48-24-4 >/dev/null
cmp "$OUT/clean/master.wav" "$OUT/clean2/master.wav"
cmp "$OUT/clean/manifest.json" "$OUT/clean2/manifest.json"
echo "deterministic: master.wav and manifest.json identical"

echo "== demo complete =="
