// Package pipeline wires demux, mapping, repair, rendition fanout, fan-in,
// remux and verification into one deterministic, resumable processing flow.
package pipeline

import (
	"errors"
	"time"

	"archivist/internal/demux"
	"archivist/internal/fanin"
	"archivist/internal/mapping"
	"archivist/internal/model"
	"archivist/internal/remux"
	"archivist/internal/repair"
	"archivist/internal/rendition"
	"archivist/internal/verify"
)

// Exit codes encode the terminal class of a run.
const (
	ExitOK            = 0
	ExitInvalidInput  = 2
	ExitUnrecovered   = 3
	ExitClockBoundary = 4
)

// StageResult is one fixture's full outcome.
type StageResult struct {
	Name       string
	Format     string
	Metrics    verify.Metrics
	Report     *repair.Report
	Boundary   *fanin.Report
	Output     *remux.Output
	StageTimes []verify.StageTime
}

// Run processes one archive payload with the given mapping and journal.
// Originals are pristine master payloads for the MASTER_PAYLOAD_MATCH check.
func Run(name, format string, archive []byte, cfg mapping.Config,
	j *repair.Journal, proxies []rendition.ProxySpec,
	originals map[string][]byte) (*StageResult, error) {

	times := &[]verify.StageTime{}
	lim := demux.DefaultLimits()

	var b *demux.Bundle
	var err error
	stage(times, "demux", func() {
		if format == "tar" {
			b, err = demux.ReadTAR(archive, lim)
		} else {
			b, err = demux.ReadZIP(archive, lim)
		}
	})
	if err != nil {
		return nil, classifyError(err)
	}
	stage(times, "index", func() { err = demux.BuildIndex(b) })
	if err != nil {
		return nil, classifyError(err)
	}
	stage(times, "mapping", func() { err = cfg.CheckBundle(b) })
	if err != nil {
		return nil, classifyError(err)
	}

	var rep *repair.Report
	stage(times, "repair", func() { rep, err = repair.RepairBundle(b, j) })
	if err != nil {
		return nil, classifyError(err)
	}

	// Rendition fanout per video track; proxy failures are isolated.
	stage(times, "fanout", func() {
		existing := map[string]bool{}
		for _, r := range b.Records {
			if r.Kind == demux.KindFrame {
				existing[r.TrackID+"/"+r.Rendition] = true
			}
		}
		for _, tr := range cfg.Tracks {
			if tr.Kind != mapping.KindVideo || len(proxies) == 0 {
				continue
			}
			var wanted []rendition.ProxySpec
			for _, p := range proxies {
				if !existing[tr.ID+"/"+p.Name] {
					wanted = append(wanted, p)
				}
			}
			if len(wanted) == 0 {
				continue
			}
			masters := cfg.FramesFor(b, tr.ID, "master")
			fan := rendition.Fanout{TrackID: tr.ID, Proxies: wanted}
			var res *rendition.Result
			res, err = fan.Run(masters)
			if err != nil {
				return
			}
			rendition.AppendProxies(b, res)
		}
	})
	if err != nil {
		return nil, classifyError(err)
	}

	// Group frame records by rendition for fan-in.
	frames := map[string][]*demux.Record{}
	for _, r := range b.Records {
		if r.Kind == demux.KindFrame {
			frames[r.Rendition] = append(frames[r.Rendition], r)
		}
	}
	var audio []*demux.Record
	for _, tr := range cfg.Tracks {
		if tr.Kind == mapping.KindAudio {
			audio = append(audio, cfg.AudioFor(b, tr.ID)...)
		}
	}
	videoTrack, audioTrack := firstTracks(cfg)

	var boundary *fanin.Report
	var clockFaults, boundaryFaults int
	// Over-budget windows are unrecovered damage (exit 3), distinct from clock
	// or boundary verification failures (exit 4).
	if rep.UnrecoverableGroups > 0 {
		return nil, classified{
			code: ExitUnrecovered,
			err: model.WithField(model.New(model.CodeUnrecoverable,
				"one or more windows exceed XOR recovery capacity"),
				"groups", rep.UnrecoverableGroups),
		}
	}
	stage(times, "fanin", func() {
		boundary, err = fanin.Check(videoTrack, audioTrack, frames, audio, rep)
		if err != nil {
			if errors.Is(err, model.ErrClock) {
				clockFaults++
			} else {
				boundaryFaults++
			}
		}
	})
	if err != nil {
		return nil, classified{code: ExitClockBoundary, err: err}
	}

	var out *remux.Output
	stage(times, "remux", func() { out, err = remux.Write(b, boundary) })
	if err != nil {
		return nil, classifyError(err)
	}

	metrics := verify.Compute(verify.Input{
		Bundle: b, Report: rep, Boundary: boundary, Output: out,
		StageTimes: *times, Originals: originals,
		ClockFaults: clockFaults, BoundaryFaults: boundaryFaults,
	})
	return &StageResult{
		Name: name, Format: format, Metrics: metrics, Report: rep,
		Boundary: boundary, Output: out, StageTimes: *times,
	}, nil
}

func firstTracks(cfg mapping.Config) (video, audio string) {
	for _, t := range cfg.Tracks {
		switch t.Kind {
		case mapping.KindVideo:
			if video == "" {
				video = t.ID
			}
		case mapping.KindAudio:
			if audio == "" {
				audio = t.ID
			}
		}
	}
	return
}

func stage(times *[]verify.StageTime, name string, fn func()) {
	start := time.Now()
	fn()
	*times = append(*times, verify.StageTime{Stage: name, Took: time.Since(start)})
}
