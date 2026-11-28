// Package pipeline wires the archival subsystems in order: source scan and
// byte-exact parsing, canonical tick ordering, chunked index checkpointing,
// cross-representation alignment, HLS manifest emission and artifact
// verification. Recovery semantics live in the index; this package only
// sequences calls and reports run-level counts.
package pipeline
