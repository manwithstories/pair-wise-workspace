// Package pipeline wires demux, mapping, repair, rendition fanout, fan-in,
// remux and verification into one deterministic, resumable processing flow
// and classifies terminal failures into process exit codes 0, 2, 3 and 4.
package pipeline
