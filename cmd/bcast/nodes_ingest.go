package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"

	"bcast/internal/audio"
	"bcast/internal/fault"
	"bcast/internal/fixture"
	"bcast/internal/ingest"
	"bcast/internal/manifest"
	"bcast/internal/timeline"

	"github.com/asticode/go-astiav"
)

// probeFile describes the demuxed container.
type probeFile struct {
	Tracks     []manifest.Track `json:"tracks"`
	DurationUs int64            `json:"duration_us"`
	AudioIndex int              `json:"audio_index"`
	VideoIndex int              `json:"video_index"`
}

// decodedMeta accompanies the raw PCM sidecar.
type decodedMeta struct {
	Rate     int   `json:"rate"`
	Channels int   `json:"channels"`
	Frames   int64 `json:"frames"`
}

// nodeIngest repairs the RTP trace into a clean TS file.
func nodeIngest(o pipelineOpts, p paths) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		f, err := os.Open(o.fixture.TracePath)
		if err != nil {
			return "", fault.Wrap(fault.KindIO, "ingest", err, "open trace")
		}
		defer f.Close()
		tr, err := ingest.NewTraceReader(f)
		if err != nil {
			return "", err
		}
		rep, err := ingest.OpenRepairStore(o.fixture.RepairPath)
		if err != nil {
			return "", err
		}
		buf := ingest.NewBuffer(256, 8, rep)

		tmp := p.repairedTS + ".part"
		out, err := os.Create(tmp)
		if err != nil {
			return "", fault.Wrap(fault.KindIO, "ingest", err, "create repaired ts")
		}
		stats := map[string]int{}
		fail := func(err error) (string, error) {
			out.Close()
			os.Remove(tmp)
			return "", err
		}
		writePayloads := func(payloads [][]byte) error {
			for _, b := range payloads {
				if _, err := out.Write(b); err != nil {
					return fault.Wrap(fault.KindIO, "ingest", err, "write repaired ts")
				}
			}
			return nil
		}
		for {
			pkt, err := tr.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return fail(err)
			}
			if err := buf.Push(pkt); err != nil {
				return fail(err)
			}
			for {
				b, err := buf.Pop()
				if err != nil {
					return fail(err)
				}
				if b == nil {
					break
				}
				if err := writePayloads([][]byte{b}); err != nil {
					return fail(err)
				}
			}
		}
		rest, err := buf.Flush()
		if err != nil {
			return fail(err)
		}
		if err := writePayloads(rest); err != nil {
			return fail(err)
		}
		if err := out.Close(); err != nil {
			return fail(fault.Wrap(fault.KindIO, "ingest", err, "close repaired ts"))
		}
		if err := os.Rename(tmp, p.repairedTS); err != nil {
			os.Remove(tmp)
			return "", fault.Wrap(fault.KindIO, "ingest", err, "rename repaired ts")
		}
		st := buf.Stats()
		stats["received"] = st.Received
		stats["duplicate_packets"] = st.Duplicates
		stats["reordered_packets"] = st.Reordered
		stats["late_packets"] = st.Late
		stats["lost_packets"] = st.Lost
		stats["repaired_packets"] = st.Repaired
		stats["sequence_wraps"] = st.Wraps
		if err := writeJSONAtomic(p.ingestStats, stats); err != nil {
			return "", fault.Wrap(fault.KindIO, "ingest", err, "write ingest stats")
		}
		return hashFile(p.repairedTS)
	}
}

// nodeProbe validates codecs and records per-track timing.
func nodeProbe(o pipelineOpts, p paths) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		pf, err := probeContainer(p.repairedTS)
		if err != nil {
			return "", err
		}
		// Cross-check the supplier's declared duration.
		declared, err := fixture.SupplierDuration(o.fixture.SupplierManifestPath)
		if err != nil {
			return "", err
		}
		if d := declared - pf.DurationUs; d > 300_000 || d < -300_000 {
			return "", fault.New(fault.KindManifestMismatch, "probe", -1, -1,
				"supplier duration does not match container")
		}
		if err := writeJSONAtomic(p.probeJSON, pf); err != nil {
			return "", fault.Wrap(fault.KindIO, "probe", err, "write probe")
		}
		return hashFile(p.probeJSON)
	}
}

// probeContainer demuxes a TS file, validates the codec set and measures
// per-track timing by walking every packet, so the numbers are independent
// of container-level estimates and mux-delay shifts cancel out.
func probeContainer(path string) (*probeFile, error) {
	fc := astiav.AllocFormatContext()
	if err := fc.OpenInput(path, nil, nil); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "probe", err, "open input")
	}
	defer fc.CloseInput()
	defer fc.Free()
	if err := fc.FindStreamInfo(nil); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "probe", err, "find stream info")
	}
	pf := &probeFile{AudioIndex: -1, VideoIndex: -1}
	tb := map[int]astiav.Rational{}
	for _, st := range fc.Streams() {
		cp := st.CodecParameters()
		tr := manifest.Track{ID: st.Index(), TimeBase: st.TimeBase().String()}
		switch cp.CodecID() {
		case astiav.CodecIDH264:
			tr.Kind, tr.Codec = "video", "h264"
			pf.VideoIndex = st.Index()
		case astiav.CodecIDAac:
			tr.Kind, tr.Codec = "audio", "aac"
			pf.AudioIndex = st.Index()
		default:
			return nil, fault.New(fault.KindUnknownCodec, "probe", st.Index(), -1,
				"unsupported codec "+cp.CodecID().String())
		}
		tb[st.Index()] = st.TimeBase()
		pf.Tracks = append(pf.Tracks, tr)
	}
	if pf.AudioIndex < 0 || pf.VideoIndex < 0 {
		return nil, fault.New(fault.KindCorrupt, "probe", -1, -1, "missing audio or video track")
	}

	// Walk all packets for exact per-track start/end.
	start := map[int]int64{}
	end := map[int]int64{}
	pkt := astiav.AllocPacket()
	defer pkt.Free()
	for {
		if err := fc.ReadFrame(pkt); err != nil {
			break // EOF or unreadable tail: what we have is what exists
		}
		idx := pkt.StreamIndex()
		if pts := pkt.Pts(); pts >= 0 {
			if _, ok := start[idx]; !ok || pts < start[idx] {
				start[idx] = pts
			}
			if e := pts + pkt.Duration(); e > end[idx] {
				end[idx] = e
			}
		}
		pkt.Unref()
	}
	minStart := int64(-1)
	for _, s := range start {
		if minStart < 0 || s < minStart {
			minStart = s
		}
	}
	for i := range pf.Tracks {
		idx := pf.Tracks[i].ID
		r := tb[idx]
		toUs := func(v int64) int64 { return v * int64(r.Num()) * 1_000_000 / int64(r.Den()) }
		pf.Tracks[i].StartUs = toUs(start[idx] - minStart)
		pf.Tracks[i].DurationUs = toUs(end[idx] - start[idx])
		if e := toUs(end[idx] - minStart); e > pf.DurationUs {
			pf.DurationUs = e
		}
	}
	return pf, nil
}

func rescale90kToUs(v int64, tb astiav.Rational) int64 {
	if v <= 0 {
		return 0
	}
	return v * int64(tb.Num()) * 1_000_000 / int64(tb.Den())
}

// nodeDecode decodes the audio track to 48 kHz PCM and checks PTS
// monotonicity across all tracks.
func nodeDecode(o pipelineOpts, p paths) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		var pf probeFile
		if err := readJSON(p.probeJSON, &pf); err != nil {
			return "", err
		}
		pcm, err := decodeAudioToPCM(p.repairedTS, pf.AudioIndex, true)
		if err != nil {
			return "", err
		}
		if err := writePCM(p.decodedPCM, pcm); err != nil {
			return "", err
		}
		meta := decodedMeta{Rate: pcm.Rate, Channels: pcm.Channels, Frames: pcm.Frames()}
		if err := writeJSONAtomic(p.decodedJSON, meta); err != nil {
			return "", fault.Wrap(fault.KindIO, "decode", err, "write decoded meta")
		}
		return hashFile(p.decodedPCM)
	}
}

// decodeAudioToPCM demuxes path, checks PTS monotonicity on every track and
// decodes the given audio stream, resampled to 48 kHz.
func decodeAudioToPCM(path string, audioIndex int, checkPTS bool) (*audio.PCM, error) {
	fc := astiav.AllocFormatContext()
	if err := fc.OpenInput(path, nil, nil); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "decode", err, "open input")
	}
	defer fc.CloseInput()
	defer fc.Free()
	if err := fc.FindStreamInfo(nil); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "decode", err, "find stream info")
	}
	var audioStream *astiav.Stream
	for _, st := range fc.Streams() {
		if st.Index() == audioIndex {
			audioStream = st
		}
	}
	if audioStream == nil {
		return nil, fault.New(fault.KindCorrupt, "decode", audioIndex, -1, "audio stream missing")
	}
	dec := astiav.FindDecoder(audioStream.CodecParameters().CodecID())
	if dec == nil {
		return nil, fault.New(fault.KindUnknownCodec, "decode", audioIndex, -1, "no decoder")
	}
	cc := astiav.AllocCodecContext(dec)
	defer cc.Free()
	if err := audioStream.CodecParameters().ToCodecContext(cc); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "decode", err, "codec parameters")
	}
	if err := cc.Open(dec, nil); err != nil {
		return nil, fault.Wrap(fault.KindCorrupt, "decode", err, "open decoder")
	}

	checker := timeline.NewPTSChecker()
	pkt := astiav.AllocPacket()
	defer pkt.Free()
	frame := astiav.AllocFrame()
	defer frame.Free()
	var out audio.PCM
	flushDecoder := func() error {
		if err := cc.SendPacket(nil); err != nil {
			return fault.Wrap(fault.KindCorrupt, "decode", err, "flush decoder")
		}
		for {
			if err := cc.ReceiveFrame(frame); err != nil {
				if errors.Is(err, astiav.ErrEof) || errors.Is(err, astiav.ErrEagain) {
					return nil
				}
				return fault.Wrap(fault.KindCorrupt, "decode", err, "drain decoder")
			}
			piece, err := audio.FrameToPCM(frame)
			if err != nil {
				return err
			}
			out.Rate = piece.Rate
			out.Channels = piece.Channels
			out.Samples = append(out.Samples, piece.Samples...)
			frame.Unref()
		}
	}
	for {
		if err := fc.ReadFrame(pkt); err != nil {
			if errors.Is(err, astiav.ErrEof) {
				break
			}
			return nil, fault.Wrap(fault.KindCorrupt, "decode", err, "read frame")
		}
		if checkPTS && pkt.Pts() >= 0 {
			if err := checker.Check(pkt.StreamIndex(), pkt.Pts()); err != nil {
				pkt.Unref()
				return nil, err
			}
		}
		if pkt.StreamIndex() == audioIndex {
			if err := cc.SendPacket(pkt); err != nil {
				pkt.Unref()
				return nil, fault.Wrap(fault.KindCorrupt, "decode", err, "send packet")
			}
			for {
				if err := cc.ReceiveFrame(frame); err != nil {
					if errors.Is(err, astiav.ErrEagain) {
						break
					}
					pkt.Unref()
					return nil, fault.Wrap(fault.KindCorrupt, "decode", err, "receive frame")
				}
				piece, err := audio.FrameToPCM(frame)
				if err != nil {
					pkt.Unref()
					return nil, err
				}
				out.Rate = piece.Rate
				out.Channels = piece.Channels
				out.Samples = append(out.Samples, piece.Samples...)
				frame.Unref()
			}
		}
		pkt.Unref()
	}
	if err := flushDecoder(); err != nil {
		return nil, err
	}
	return audio.Resample(&out, audio.OutRate)
}

// writePCM persists interleaved float64 samples.
func writePCM(path string, p *audio.PCM) error {
	f, err := os.Create(path)
	if err != nil {
		return fault.Wrap(fault.KindIO, "audio-normalize", err, "create pcm")
	}
	defer f.Close()
	buf := make([]byte, 8*len(p.Samples))
	for i, v := range p.Samples {
		binary.LittleEndian.PutUint64(buf[i*8:], mathFloat64bits(v))
	}
	if _, err := f.Write(buf); err != nil {
		return fault.Wrap(fault.KindIO, "audio-normalize", err, "write pcm")
	}
	return nil
}

// readPCM loads interleaved float64 samples.
func readPCM(path string, rate, channels int) (*audio.PCM, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.Wrap(fault.KindIO, "audio-normalize", err, "read pcm")
	}
	p := &audio.PCM{Rate: rate, Channels: channels, Samples: make([]float64, len(b)/8)}
	for i := range p.Samples {
		p.Samples[i] = mathFloat64frombits(binary.LittleEndian.Uint64(b[i*8:]))
	}
	return p, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fault.Wrap(fault.KindIO, "dag", err, "read "+path)
	}
	if err := jsonUnmarshal(b, v); err != nil {
		return fault.Wrap(fault.KindCorrupt, "dag", err, "parse "+path)
	}
	return nil
}
