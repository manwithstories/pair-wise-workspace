// Package metadata defines the timed-event model (captions, chapters and
// ID3/emsg/SEI events) and its JSONL encoding. Each event records its source
// clock and raw source timestamp alongside the mapped shared-timeline
// nanoseconds so every output line stays traceable to its origin clock.
package metadata

import (
	"bufio"
	"encoding/json"
	"io"
)

// Event kinds carried by the ledger.
const (
	KindCaption = "caption"
	KindChapter = "chapter"
	KindID3     = "id3"
	KindEMSG    = "emsg"
	KindSEI     = "sei"
)

// Event is one timed metadata item.
type Event struct {
	Track     string `json:"track"`                // logical track id, e.g. "subs", "video"
	Kind      string `json:"kind"`                 // one of the Kind* constants
	SrcClock  string `json:"src_clock"`            // source clock name, e.g. "meta90k"
	SrcTS     int64  `json:"src_ts"`               // timestamp on the source clock
	TimeNs    int64  `json:"time_ns"`              // mapped shared-timeline nanoseconds
	DurNs     int64  `json:"dur_ns"`               // duration, 0 for instantaneous events
	ArrivalNs int64  `json:"arrival_ns,omitempty"` // capture arrival on shared timeline
	Payload   string `json:"payload"`              // caption text, chapter title, ID3/emsg/SEI body
}

// EncodeJSONL writes events as one JSON object per line.
func EncodeJSONL(w io.Writer, events []Event) error {
	bw := bufio.NewWriter(w)
	enc := json.NewEncoder(bw)
	for _, ev := range events {
		if err := enc.Encode(ev); err != nil {
			return err
		}
	}
	return bw.Flush()
}

// DecodeJSONL reads events written by EncodeJSONL.
func DecodeJSONL(r io.Reader) ([]Event, error) {
	var out []Event
	dec := json.NewDecoder(bufio.NewReader(r))
	for {
		var ev Event
		err := dec.Decode(&ev)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
}
