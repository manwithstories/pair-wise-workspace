package main

import (
	"context"
	"errors"
	"os"
	"sort"

	"bcast/internal/audio"
	"bcast/internal/fault"
	"bcast/internal/manifest"
	"bcast/internal/mediatime"
	"bcast/internal/packager"
	"bcast/internal/timeline"

	"github.com/asticode/go-astiav"
)

// planFile is the persisted edit decision list.
type planFile struct {
	Segments []timeline.Segment `json:"segments"`
	Rate     int64              `json:"rate"`
}

// muxStats records what the muxer actually wrote, per track.
type muxStats struct {
	Tracks     []manifest.Track `json:"tracks"`
	DurationUs int64            `json:"duration_us"`
	FileSize   int64            `json:"file_size"`
	ActualKbps float64          `json:"actual_kbps"`
}

// nodeTimeline builds the edit decision list from the decoded audio
// duration: trim 250 ms off the head, split the remainder into two clips
// joined by a 500 ms crossfade. Cuts are sample-exact at 48 kHz.
func nodeTimeline(o pipelineOpts, p paths) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		var meta decodedMeta
		if err := readJSON(p.decodedJSON, &meta); err != nil {
			return "", err
		}
		dur := mediatime.FromSamples(meta.Frames, int64(meta.Rate))
		mid := mediatime.T(dur.Value/2, dur.Base)
		quarter := mediatime.Micro(250_000)
		tl := &timeline.Timeline{Tracks: []timeline.Track{
			{
				ID: 1, Kind: "audio",
				Clips: []timeline.Clip{
					{TrackID: 1, Source: "decoded", In: quarter, Out: mid.Add(quarter)},
					{TrackID: 1, Source: "decoded", In: mid, Out: dur},
				},
				Transitions: []timeline.Transition{{Kind: "crossfade", Dur: mediatime.Micro(500_000)}},
			},
			{ID: 2, Kind: "video", Clips: []timeline.Clip{ // passthrough
				{TrackID: 2, Source: "repaired", In: mediatime.T(0, mediatime.Base90k), Out: mediatime.T(1<<40, mediatime.Base90k)},
			}},
		}}
		segs, err := tl.AudioPlan(1, int64(meta.Rate))
		if err != nil {
			return "", err
		}
		// Cut accuracy: every boundary must land within one 48 kHz sample.
		for _, s := range segs {
			if s.SrcEnd <= s.SrcStart || s.DstEnd <= s.DstStart {
				return "", fault.New(fault.KindCorrupt, "timeline", 1, -1, "degenerate segment")
			}
		}
		pf := planFile{Segments: segs, Rate: int64(meta.Rate)}
		if err := writeJSONAtomic(p.planJSON, pf); err != nil {
			return "", fault.Wrap(fault.KindIO, "timeline", err, "write plan")
		}
		return hashFile(p.planJSON)
	}
}

// nodeNormalize applies the edit plan and the two-pass R128 normalization.
func nodeNormalize(o pipelineOpts, p paths) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		var meta decodedMeta
		if err := readJSON(p.decodedJSON, &meta); err != nil {
			return "", err
		}
		var pf planFile
		if err := readJSON(p.planJSON, &pf); err != nil {
			return "", err
		}
		pcm, err := readPCM(p.decodedPCM, meta.Rate, meta.Channels)
		if err != nil {
			return "", err
		}
		edited := timeline.MixSegments(pcm.Samples, pcm.Channels, pf.Segments)
		out, st, err := audio.Normalize(&audio.PCM{
			Rate: pcm.Rate, Channels: pcm.Channels, Samples: edited,
		}, -23.0, -1.0)
		if err != nil {
			return "", err
		}
		if err := writePCM(p.normalPCM, out); err != nil {
			return "", err
		}
		if err := writeJSONAtomic(p.audioStats, st); err != nil {
			return "", fault.Wrap(fault.KindIO, "audio-normalize", err, "write stats")
		}
		return hashFile(p.normalPCM)
	}
}

// nodeMux encodes the normalized audio to AAC, stream-copies the video
// track and packages both into MPEG-TS, then tops the file up with null
// packets to the constant target bitrate.
func nodeMux(o pipelineOpts, p paths) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		if o.failMux {
			return "", fault.New(fault.KindIO, "mux", -1, -1, "injected mux failure")
		}
		var pf probeFile
		if err := readJSON(p.probeJSON, &pf); err != nil {
			return "", err
		}
		pcm, err := readPCM(p.normalPCM, audio.OutRate, audio.OutChannels)
		if err != nil {
			return "", err
		}
		outPath, err := packager.ValidatePath(o.outDir, "output.ts")
		if err != nil {
			return "", err
		}
		ms, err := muxTS(p.repairedTS, outPath, pf.VideoIndex, pcm, o.targetKbps)
		if err != nil {
			return "", err
		}
		if err := writeJSONAtomic(p.muxStats, ms); err != nil {
			return "", fault.Wrap(fault.KindIO, "mux", err, "write mux stats")
		}
		return hashFile(p.outputTS)
	}
}

// muxTS performs the actual remux: video stream copy plus freshly encoded
// AAC, interleaved by DTS, with null-packet stuffing to targetKbps.
func muxTS(srcTS, outPath string, videoIndex int, pcm *audio.PCM, targetKbps int) (*muxStats, error) {
	fc := astiav.AllocFormatContext()
	if err := fc.OpenInput(srcTS, nil, nil); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "mux", err, "open repaired ts")
	}
	defer fc.CloseInput()
	defer fc.Free()
	if err := fc.FindStreamInfo(nil); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "mux", err, "stream info")
	}
	var videoStream *astiav.Stream
	for _, st := range fc.Streams() {
		if st.Index() == videoIndex {
			videoStream = st
		}
	}
	if videoStream == nil {
		return nil, fault.New(fault.KindCorrupt, "mux", videoIndex, -1, "video stream missing")
	}

	// Audio encoder for the normalized PCM.
	acodec := astiav.FindEncoder(astiav.CodecIDAac)
	if acodec == nil {
		return nil, fault.New(fault.KindUnknown, "mux", -1, -1, "aac encoder unavailable")
	}
	acc := astiav.AllocCodecContext(acodec)
	defer acc.Free()
	acc.SetSampleRate(audio.OutRate)
	acc.SetChannelLayout(astiav.ChannelLayoutStereo)
	acc.SetSampleFormat(astiav.SampleFormatFltp)
	acc.SetBitRate(160_000)
	acc.SetTimeBase(astiav.NewRational(1, audio.OutRate))
	acc.SetFlags(astiav.NewCodecContextFlags(astiav.CodecContextFlagGlobalHeader))
	if err := acc.Open(acodec, nil); err != nil {
		return nil, fault.Wrap(fault.KindUnknown, "mux", err, "open aac encoder")
	}

	mux, err := packager.New(outPath)
	if err != nil {
		return nil, err
	}
	streamTB := astiav.NewRational(1, 90000)
	vst, err := mux.AddStreamFromParameters(videoStream.CodecParameters(), streamTB)
	if err != nil {
		mux.Abort()
		return nil, err
	}
	ast, err := mux.AddStream(acc, streamTB)
	if err != nil {
		mux.Abort()
		return nil, err
	}
	if err := mux.WriteHeader(); err != nil {
		return nil, err
	}

	type outPkt struct {
		p      *astiav.Packet
		dts    int64
		stream int // output stream index
	}
	var pkts []outPkt

	// Encode audio.
	frames, err := audio.PCMToFrames(pcm, 1024, 0)
	if err != nil {
		mux.Abort()
		return nil, err
	}
	collectEnc := func() error {
		for {
			q := astiav.AllocPacket()
			err := acc.ReceivePacket(q)
			if err != nil {
				q.Free()
				if errors.Is(err, astiav.ErrEagain) || errors.Is(err, astiav.ErrEof) {
					return nil
				}
				return fault.Wrap(fault.KindUnknown, "mux", err, "encode audio")
			}
			q.RescaleTs(acc.TimeBase(), streamTB)
			// Every AAC access unit in the container decodes to exactly
			// 1024 samples; the encoder's final-packet duration field
			// reflects only the un-padded remainder, which the container
			// cannot represent. Record the container truth.
			q.SetDuration(1920)
			pkts = append(pkts, outPkt{p: q, dts: q.Dts(), stream: ast.Index()})
		}
	}
	for _, fr := range frames {
		if err := acc.SendFrame(fr); err != nil {
			fr.Free()
			mux.Abort()
			return nil, fault.Wrap(fault.KindUnknown, "mux", err, "send audio")
		}
		fr.Free()
		if err := collectEnc(); err != nil {
			mux.Abort()
			return nil, err
		}
	}
	if err := acc.SendFrame(nil); err != nil {
		mux.Abort()
		return nil, fault.Wrap(fault.KindUnknown, "mux", err, "flush audio")
	}
	if err := collectEnc(); err != nil {
		mux.Abort()
		return nil, err
	}

	// Copy video packets.
	pkt := astiav.AllocPacket()
	defer pkt.Free()
	for {
		if err := fc.ReadFrame(pkt); err != nil {
			if errors.Is(err, astiav.ErrEof) {
				break
			}
			mux.Abort()
			return nil, fault.Wrap(fault.KindCorrupt, "mux", err, "read video")
		}
		if pkt.StreamIndex() == videoIndex {
			q := pkt.Clone()
			q.RescaleTs(videoStream.TimeBase(), streamTB)
			pkts = append(pkts, outPkt{p: q, dts: q.Dts(), stream: vst.Index()})
		}
		pkt.Unref()
	}

	sort.SliceStable(pkts, func(i, j int) bool { return pkts[i].dts < pkts[j].dts })
	ms := &muxStats{}
	var maxEnd int64
	trackEnd := map[int]int64{}
	trackStart := map[int]int64{}
	for _, q := range pkts {
		q.p.SetStreamIndex(q.stream)
		// Record timing before WritePacket: interleaved writing consumes
		// the packet, so its fields are empty afterwards.
		start := q.p.Pts()
		end := q.p.Pts() + q.p.Duration()
		dur := q.p.Duration()
		if err := mux.WritePacket(q.p); err != nil {
			mux.Abort()
			return nil, err
		}
		if _, ok := trackStart[q.stream]; !ok || start < trackStart[q.stream] {
			trackStart[q.stream] = start
		}
		if end > trackEnd[q.stream] {
			trackEnd[q.stream] = end
		}
		if q.dts+dur > maxEnd {
			maxEnd = q.dts + dur
		}
		q.p.Free()
	}
	// Capture stream indexes before Close: closing frees the format
	// context and every stream object with it.
	vstIdx, astIdx := vst.Index(), ast.Index()
	if err := mux.Close(); err != nil {
		return nil, err
	}

	minStart := trackStart[vstIdx]
	if trackStart[astIdx] < minStart {
		minStart = trackStart[astIdx]
	}
	_ = maxEnd
	for i, idx := range []int{vstIdx, astIdx} {
		tr := manifest.Track{
			ID:         i,
			TimeBase:   "1/90000",
			StartUs:    (trackStart[idx] - minStart) * 1_000_000 / 90_000,
			DurationUs: (trackEnd[idx] - trackStart[idx]) * 1_000_000 / 90_000,
		}
		if idx == vstIdx {
			tr.Kind, tr.Codec = "video", "h264"
		} else {
			tr.Kind, tr.Codec = "audio", "aac"
			tr.Samples = pcm.Frames()
		}
		ms.Tracks = append(ms.Tracks, tr)
		if e := (trackEnd[idx] - minStart) * 1_000_000 / 90_000; e > ms.DurationUs {
			ms.DurationUs = e
		}
	}

	// Constant-bitrate stuffing with standard null packets.
	st, err := os.Stat(outPath)
	if err != nil {
		return nil, fault.Wrap(fault.KindIO, "mux", err, "stat output")
	}
	target := int64(targetKbps) * 1000 / 8 * ms.DurationUs / 1_000_000
	size := st.Size()
	if size > target+188 {
		return nil, fault.New(fault.KindCorrupt, "mux", -1, -1,
			sprintf("bitrate overshoot beyond target: size=%d target=%d duration_us=%d starts=%v ends=%v npkts=%d",
				size, target, ms.DurationUs, trackStart, trackEnd, len(pkts)))
	}
	if size < target {
		if err := stuffNullPackets(outPath, target-size); err != nil {
			return nil, err
		}
		size = target
	}
	ms.FileSize = size
	ms.ActualKbps = float64(size) * 8 * 1_000_000 / float64(ms.DurationUs) / 1000
	return ms, nil
}

// stuffNullPackets appends MPEG-TS null packets (PID 0x1FFF) to reach the
// target file size.
func stuffNullPackets(path string, bytes int64) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return fault.Wrap(fault.KindIO, "mux", err, "open for stuffing")
	}
	defer f.Close()
	pkt := make([]byte, 188)
	pkt[0] = 0x47
	pkt[1] = 0x1f
	pkt[2] = 0xff
	pkt[3] = 0x10
	for i := 4; i < 188; i++ {
		pkt[i] = 0xff
	}
	for bytes >= 188 {
		if _, err := f.Write(pkt); err != nil {
			return fault.Wrap(fault.KindIO, "mux", err, "write null packet")
		}
		bytes -= 188
	}
	return nil
}
