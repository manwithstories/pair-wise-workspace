package pipeline

// computeBitrate 依据 mdat 样本总字节与时间线时长计算实际码率，
// 并给出相对目标码率的偏差百分比（绝对值）。
func computeBitrate(o *RepOutcome) {
	if o.Track == nil || o.Timeline == nil || len(o.Timeline.Samples) == 0 {
		return
	}
	var payloadBytes int64
	for _, r := range o.Track.SampleRanges {
		payloadBytes += r.End - r.Start
	}
	// 时长取末样本 DTS+delta（轨道刻度），换算为秒。
	last := o.Timeline.Samples[len(o.Timeline.Samples)-1]
	durTicks := last.DTS + int64(sttsDelta(o.Track, last.Idx))
	if durTicks <= 0 || o.Track.Timescale == 0 {
		return
	}
	seconds := float64(durTicks) / float64(o.Track.Timescale)
	o.ActualBPS = int64(float64(payloadBytes*8) / seconds)
	if o.TargetBPS > 0 {
		diff := o.ActualBPS - o.TargetBPS
		if diff < 0 {
			diff = -diff
		}
		o.Deviation = float64(diff) * 100.0 / float64(o.TargetBPS)
	}
}
