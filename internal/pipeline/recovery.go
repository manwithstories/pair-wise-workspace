package pipeline

import (
	"encoding/json"
	"io"

	"mediad/internal/edit"
	"mediad/internal/manifest"
	"mediad/internal/txn"
)

// copyAll streams r into w, used for hashing without full-file loads.
func copyAll(w io.Writer, r io.Reader) (int64, error) {
	buf := make([]byte, 1<<16)
	var total int64
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return total, werr
			}
			total += int64(n)
		}
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

// restoreProbe rebuilds the in-memory probe bundle after a committed probe
// stage. Rather than deserializing every packet from the journal (which
// would bloat the WAL), it re-runs the fast streaming scan. Probe outputs
// are deterministic, so the rebuilt bundle matches the original commit; the
// journaled summary is cross-checked to detect any source tampering.
func restoreProbe(j *txn.Journal, m *manifest.Manifest) (*probeBundle, int, error) {
	rec := j.Committed(txn.StageProbe)
	var committed probeSummary
	if rec != nil {
		if err := json.Unmarshal([]byte(rec.Payload), &committed); err != nil {
			return nil, ExitGeneric, err
		}
	}
	bundle, err := runProbe(m)
	if err != nil {
		return nil, ExitGeneric, err
	}
	if rec != nil &&
		(bundle.stats.Damaged != committed.Damaged ||
			bundle.stats.LocateErrorPackets != committed.LocateErrorPackets ||
			bundle.stats.DamageOffsetBytes != committed.DamageOffsetBytes) {
		return nil, ExitGeneric, errJournalState("probe result diverges from committed journal")
	}
	return bundle, ExitOK, nil
}

// restorePlan rebuilds the edit plan deterministically from the restored
// probe bundle, so a committed edit stage never redoes work.
func restorePlan(j *txn.Journal, m *manifest.Manifest, b *probeBundle) ([]edit.MappedEdit, int, error) {
	plan, err := runEdit(m, b)
	if err != nil {
		return nil, ExitGeneric, err
	}
	return plan, ExitOK, nil
}

// restoreAudio reads the committed audio stats back from the journal.
func restoreAudio(j *txn.Journal) (*Stats, int, error) {
	rec := j.Committed(txn.StageAudio)
	if rec == nil {
		return nil, ExitGeneric, errJournalState("audio stage missing commit")
	}
	var st Stats
	if err := json.Unmarshal([]byte(rec.Payload), &st); err != nil {
		return nil, ExitGeneric, err
	}
	return &st, ExitOK, nil
}

func errJournalState(msg string) error {
	return &journalStateError{msg: msg}
}

type journalStateError struct{ msg string }

func (e *journalStateError) Error() string { return e.msg }
