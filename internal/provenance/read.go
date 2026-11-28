package provenance

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"metaflow/internal/model"
)

// ReadEntries loads a ledger as a slice, for verification and tests.
func ReadEntries(dir string) ([]Entry, error) {
	f, err := os.Open(filepath.Join(dir, LedgerName))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

// DigestFromEvents folds a slice of events into the same digest the writer
// produces, letting a verifier recompute output_sha256 without a checkpoint.
func DigestFromEvents(evs []model.Event, pageOf func(int) int) string {
	d := &rollingDigest{}
	for i, ev := range evs {
		d.add(pageOf(i), ev)
	}
	if !d.set {
		return ""
	}
	return hex.EncodeToString(d.h[:])
}
