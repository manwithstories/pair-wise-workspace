package demux

import "archivist/internal/model"

// RebuildFromSidecars exposes the sidecar-only manifest rebuild for callers
// and tests that want to inspect the result without attaching metadata.
func RebuildFromSidecars(b *Bundle) (*Manifest, error) {
	return rebuildFromSidecars(b)
}

// rebuildFromSidecars reconstructs a manifest solely from sidecar records.
// Frame sidecars live under sidecar/<track>/<rend>/<seq>.json; audio sidecars
// live under sidecar/audio/<track>/<seq>.json.
func rebuildFromSidecars(b *Bundle) (*Manifest, error) {
	man := &Manifest{Version: 1}
	for _, r := range b.Records {
		if r.Kind != KindSidecar {
			continue
		}
		if r.Rendition == "@audio" {
			as, err := parseAudioSidecar(r.Payload)
			if err != nil {
				return nil, model.Wrap(model.CodeIllegalRecord, "bad audio sidecar "+r.Path, err)
			}
			man.Audio = append(man.Audio, AudioMeta{
				TrackID: as.TrackID, Seq: as.Seq, Window: as.Window,
				SampleStart: as.SampleStart, SampleCount: as.SampleCount,
				PTS: as.PTS, Hash: as.Hash,
			})
			continue
		}
		fs, err := parseFrameSidecar(r.Payload)
		if err != nil {
			return nil, model.Wrap(model.CodeIllegalRecord, "bad frame sidecar "+r.Path, err)
		}
		man.Frames = append(man.Frames, FrameMeta{
			TrackID: fs.TrackID, Rendition: fs.Rendition, Seq: fs.Seq,
			Window: fs.Window, PTS: fs.PTS, Duration: fs.Duration,
			Hash: fs.Hash,
		})
	}
	if len(man.Frames) == 0 {
		return nil, model.New(model.CodeIllegalRecord, "index rebuild found no frame metadata")
	}
	// Parity blocks without a manifest cannot carry hashes; recompute mode in
	// repair tolerates empty parity hashes, so parity metadata stays empty.
	return man, nil
}

// SidecarHash exposes the hash a sidecar promised, used by rebuild tests.
func SidecarHash(b *Bundle, track, rend string, seq int64) (string, bool) {
	for _, r := range b.Records {
		if r.Kind == KindSidecar && r.TrackID == track && r.Rendition == rend && r.Seq == seq {
			if fs, err := parseFrameSidecar(r.Payload); err == nil {
				return fs.Hash, true
			}
		}
	}
	return "", false
}
