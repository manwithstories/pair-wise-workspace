package pipeline

import (
	"errors"
	"io"
	"os"

	"archivectl/internal/clock"
	"archivectl/internal/model"
	"archivectl/internal/rtpf"
)

// scanClock reads the archive once to collect RTCP sender reports and stream
// identities, so every media timestamp in the main pass has an anchor before
// it is mapped. Corrupt and truncated records are recorded once here.
func (r *runner) scanClock(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return model.ClassifyIO(err, nil, "open input for clock scan")
	}
	defer f.Close()
	reader, err := rtpf.NewReader(f)
	if err != nil {
		return err
	}
	r.tl = clock.New(nil)
	for {
		rec, err := reader.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			var te *rtpf.TruncatedError
			if errors.As(err, &te) {
				break
			}
			if model.IsUnrecoverable(err) {
				return err
			}
			return err
		}
		if rec.Packet == nil {
			continue
		}
		p := rec.Packet
		switch p.Kind {
		case rtpf.KindRTCP:
			if p.SR != nil && !r.tl.HasStream(p.SSRC) {
				kind, rate := clock.Audio, 48000
				if p.SSRC == r.cfg.VideoSSRC {
					kind, rate = clock.Video, 90000
				}
				r.tl.AddStream(clock.StreamSpec{SSRC: p.SSRC, Kind: kind, Rate: rate})
			}
			r.tl.ObserveSR(p)
		case rtpf.KindRTP:
			if r.tl.HasStream(p.SSRC) {
				continue
			}
			kind, rate := clock.Video, 90000
			switch p.PT {
			case r.cfg.VideoPT:
				kind, rate = clock.Video, 90000
			case r.cfg.AudioPT:
				kind, rate = clock.Audio, 48000
			default:
				continue
			}
			r.tl.AddStream(clock.StreamSpec{SSRC: p.SSRC, Kind: kind, Rate: rate})
		}
	}
	if !r.tl.HasStream(r.cfg.VideoSSRC) {
		r.tl.AddStream(clock.StreamSpec{SSRC: r.cfg.VideoSSRC, Kind: clock.Video, Rate: 90000})
	}
	if !r.tl.HasStream(r.cfg.AudioSSRC) {
		r.tl.AddStream(clock.StreamSpec{SSRC: r.cfg.AudioSSRC, Kind: clock.Audio, Rate: 48000})
	}
	return nil
}
