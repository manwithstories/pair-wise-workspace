package pipeline

import (
	"mediad/internal/audio"
	"mediad/internal/edit"
	"mediad/internal/probe"
)

// stereo32 holds the full timeline as two 48 kHz float32 channels. At
// 4 bytes/sample this is half the footprint of a float64 buffer and stays
// comfortably within the 512 MiB resident ceiling; all working copies are
// per-edit and short-lived.
type stereo32 struct {
	left  []float32
	right []float32
}

// renderResult bundles the rendered timeline with streaming loudness data.
type renderResult struct {
	buf          *stereo32
	meter        *audio.StreamingMeter
	peakLinear   float64
	silenceSlots int
	missingSlots int
}

// renderAudio streams each edit into a float32 timeline while accumulating
// EBU R128 loudness and the linear peak incrementally. Empty edits and
// missing-audio bindings remain explicit zero regions.
func renderAudio(plan []edit.MappedEdit, reports map[string]*probe.Report) *renderResult {
	total := edit.TotalOutputSamples(plan)
	res := &renderResult{
		buf:   &stereo32{left: make([]float32, total), right: make([]float32, total)},
		meter: audio.NewStreamingMeter(),
	}
	players := map[string]*audio.SourcePlayer{}
	resamplers := map[int]*audio.Resampler{}

	for _, me := range plan {
		if me.Empty {
			res.silenceSlots++
			res.feedSilence(int(me.OutLength))
			continue
		}
		if me.MissingAudio {
			res.missingSlots++
			res.silenceSlots++
			res.feedSilence(int(me.OutLength))
			continue
		}
		rep := reports[me.SourceID]
		player := players[me.SourceID]
		if player == nil {
			player = audio.NewSourcePlayer(rep.Packets, uint8(me.AudioIndex),
				me.SrcChannels, me.SrcRate)
			players[me.SourceID] = player
		}
		rs := resamplers[me.SrcRate]
		if rs == nil {
			rs, _ = audio.NewResampler(me.SrcRate)
			resamplers[me.SrcRate] = rs
		}
		res.renderOneEdit(me, player, rs)
	}
	return res
}

func (r *renderResult) feedSilence(n int) {
	// Zero samples still advance the loudness meter and its block windows.
	for i := 0; i < n; i++ {
		r.meter.Push(0, 0)
	}
}

func (r *renderResult) renderOneEdit(me edit.MappedEdit, player *audio.SourcePlayer,
	rs *audio.Resampler) {
	outLen := int(me.OutLength)
	planar := gatherSource(me, player, sourceSampleCount(me))
	left64, right64 := audio.LayoutToStereo(planar)
	rs.Reset()
	rl := rs.Process(left64, outLen)
	rr := rs.Process(right64, outLen)
	start := me.OutStart
	for i := 0; i < outLen; i++ {
		l, rrV := rl[i], rr[i]
		idx := start + int64(i)
		r.buf.left[idx] = float32(l)
		r.buf.right[idx] = float32(rrV)
		r.meter.Push(l, rrV)
		if a := absF(l); a > r.peakLinear {
			r.peakLinear = a
		}
		if a := absF(rrV); a > r.peakLinear {
			r.peakLinear = a
		}
	}
}

// applyGain normalizes the rendered timeline in place using the streaming
// loudness verdict and the accumulated peak, then returns the result.
func (r *renderResult) applyGain(targetLUFS, ceilingDBTP float64) audio.LoudnessResult {
	lufs, silence := r.meter.LUFS()
	gain := audio.GainFromLUFS(lufs, r.peakLinear, targetLUFS, ceilingDBTP, silence)
	out := audio.LoudnessResult{IntegratedLUFS: lufs, Silence: silence,
		AppliedGainDB: 20 * log10Safe(gain)}
	if !silence {
		for i := range r.buf.left {
			r.buf.left[i] = clamp32(r.buf.left[i] * float32(gain))
			r.buf.right[i] = clamp32(r.buf.right[i] * float32(gain))
		}
		// Report the post-normalization loudness actually delivered.
		final, _ := audio.MeasureFloat32(r.buf.left, r.buf.right)
		out.IntegratedLUFS = final
	}
	out.TruePeakDBTP = peakDB32(r.buf.left, r.buf.right)
	return out
}

func sourceSampleCount(me edit.MappedEdit) int {
	return int(me.SrcDuration) // mpx audio timebase is 1/srcRate by design
}

// gatherSource pulls packets whose pts falls inside the edit window and
// aligns them to a zero-based source buffer. Gaps from corrupt packets stay
// zero, producing deterministic silence fill.
func gatherSource(me edit.MappedEdit, player *audio.SourcePlayer, n int) [][]float64 {
	planar := audio.SilencePlanar(max1(me.SrcChannels), n)
	start, end := me.SrcStartPts, me.SrcStartPts+me.SrcDuration
	player.Reset()
	for {
		frame, pts, ok := player.NextFrame()
		if !ok {
			break
		}
		if pts < start {
			continue
		}
		if pts >= end {
			break
		}
		off := pts - start
		for c := 0; c < len(planar) && c < len(frame); c++ {
			for i, v := range frame[c] {
				if idx := int(off) + i; idx >= 0 && idx < n {
					planar[c][idx] = v
				}
			}
		}
	}
	return planar
}

func max1(n int) int {
	if n < 1 {
		return 1
	}
	return n
}

func absF(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func clamp32(v float32) float32 {
	if v > 1 {
		return 1
	}
	if v < -1 {
		return -1
	}
	return v
}

func log10Safe(g float64) float64 {
	if g <= 0 {
		return 0
	}
	return log10(g)
}

func peakDB32(left, right []float32) float64 {
	peak := 0.0
	for _, ch := range [][]float32{left, right} {
		for _, v := range ch {
			if a := float64(v); a < 0 {
				if -a > peak {
					peak = -a
				}
			} else if a > peak {
				peak = a
			}
		}
	}
	if peak <= 0 {
		return negInfDB()
	}
	return 20 * log10(peak)
}
