// Package fixture generates deterministic Matroska/WebM and RTP samples
// with reproducible impairments: duplicates, reordering, burst loss and
// continuously varying bandwidth. No external files are referenced.
package fixture

import (
	"crypto/sha256"
	"fmt"
	"math"
	"math/rand"
	"time"

	"github.com/pion/rtp"
)

// Stream parameters of the generated archive.
const (
	VideoFPS     = 30
	AudioFPS     = 50
	VideoPayload = 512
	AudioPayload = 96
	// audioLeadNs is a constant A/V clock offset injected into the audio
	// RTP clock, modelling skew between回传 sources.
	audioLeadNs = int64(8_400_000)
	// randomLossRate is the isolated-loss probability.
	randomLossRate = 0.03
)

// Params controls deterministic sample generation.
type Params struct {
	Seed      int64
	Duration  time.Duration
	Bandwidth string // e.g. "2Mbps"
	BurstLoss int
	Case      string // "" / "normal" / "truncated-ebml"
}

// RawPacket is one datagram in delivery order.
type RawPacket struct {
	Raw       []byte
	ArrivalNs int64
}

// Stream is one impaired RTP stream.
type Stream struct {
	Name      string
	ClockRate uint32
	FrameNs   int64
	BaseSeq   uint16
	BaseTick  uint32
	Packets   []RawPacket // delivery order, after impairments
	TotalSent int         // packets before impairments
}

// Stats counts injected impairments (reproducible per seed).
type Stats struct {
	Duplicates int
	Reordered  int
	BurstLost  int
	RandomLost int
}

// Sample is a complete generated archive plus its回传 streams.
type Sample struct {
	EBML  []byte
	Video Stream
	Audio Stream
	Stats Stats
}

// ParseBandwidth parses "2Mbps" / "512Kbps" into bits per second.
func ParseBandwidth(s string) (int64, error) {
	var v float64
	var unit string
	if _, err := fmt.Sscanf(s, "%g%s", &v, &unit); err != nil {
		return 0, fmt.Errorf("invalid bandwidth %q", s)
	}
	switch unit {
	case "Mbps":
		return int64(v * 1e6), nil
	case "Kbps":
		return int64(v * 1e3), nil
	case "bps":
		return int64(v), nil
	}
	return 0, fmt.Errorf("unknown bandwidth unit in %q", s)
}

// Generate builds the full deterministic sample.
func Generate(p Params) (*Sample, error) {
	bps, err := ParseBandwidth(p.Bandwidth)
	if err != nil {
		return nil, err
	}
	rng := rand.New(rand.NewSource(p.Seed))
	seconds := int(p.Duration.Seconds())
	if seconds <= 0 {
		return nil, fmt.Errorf("duration must be positive")
	}
	videoN := seconds * VideoFPS
	audioN := seconds * AudioFPS

	ebml, vLimit, aLimit := buildEBML(seconds, p.Case == "truncated-ebml")
	if vLimit == 0 { // not truncated
		vLimit, aLimit = videoN, audioN
	}
	amp := 40.0 * 2e6 / float64(bps) // jitter amplitude scales with bandwidth
	s := &Sample{EBML: ebml}
	s.Video = buildStream(rng, "video", 90000, VideoFPS, videoN, vLimit,
		1000, math.MaxUint32-90000*60+1, VideoPayload, 0, amp, p.BurstLoss, &s.Stats)
	s.Audio = buildStream(rng, "audio", 48000, AudioFPS, audioN, aLimit,
		5000, math.MaxUint32-48000*30+1, AudioPayload, audioLeadNs, amp, 0, &s.Stats)
	return s, nil
}

// payload derives deterministic block bytes.
func payload(tag string, k, size int) []byte {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s-%d", tag, k)))
	out := make([]byte, size)
	for i := range out {
		out[i] = h[i%len(h)]
	}
	return out
}

// marshalRTP builds one wire-format RTP packet via Pion.
func marshalRTP(seq uint16, tick uint32, ssrc uint32, pl []byte) []byte {
	p := &rtp.Packet{
		Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: tick, SSRC: ssrc},
		Payload: pl,
	}
	raw, err := p.Marshal()
	if err != nil {
		panic(err) // unreachable: inputs are always well-formed here
	}
	return raw
}

// buildStream creates one impaired RTP stream. limit caps how many
// scheduled packets exist (truncated case); burstLen drops a consecutive
// run (video only). Statistics accumulate into st.
func buildStream(rng *rand.Rand, name string, rate uint32, fps, total, limit int,
	baseSeq uint16, baseTick uint32, payloadSize int, leadNs int64,
	amp float64, burstLen int, st *Stats) Stream {
	type sent struct {
		raw     []byte
		arrival int64
	}
	frameNs := int64(1e9) / int64(fps)
	var pkts []sent
	for k := 0; k < limit; k++ {
		tick := baseTick + uint32(uint64(k)*uint64(rate)/uint64(fps)) + uint32(leadNs*int64(rate)/1e9)
		sendNs := int64(k) * frameNs
		delay := 100e6 + amp*1e6*math.Sin(2*math.Pi*float64(sendNs)/17e9) +
			float64(rng.Int63n(41)-20)*1e6
		raw := marshalRTP(baseSeq+uint16(k), tick, uint32(rate), payload(name, k, payloadSize))
		pkts = append(pkts, sent{raw, sendNs + int64(delay)})
	}
	// burst loss: drop a consecutive run at 40% of the stream
	if burstLen > 0 && len(pkts) > burstLen+10 {
		start := len(pkts) * 2 / 5
		pkts = append(pkts[:start], pkts[start+burstLen:]...)
		st.BurstLost += burstLen
	}
	// isolated random loss
	kept := pkts[:0]
	for _, p := range pkts {
		if rng.Float64() < randomLossRate {
			st.RandomLost++
			continue
		}
		kept = append(kept, p)
	}
	pkts = kept
	// reordering: swap every 250th adjacent pair
	for i := 250; i+1 < len(pkts); i += 250 {
		pkts[i], pkts[i+1] = pkts[i+1], pkts[i]
		st.Reordered++
	}
	// duplicates: re-inject every 400th packet
	var withDups []RawPacket
	for i, p := range pkts {
		withDups = append(withDups, RawPacket{Raw: p.raw, ArrivalNs: p.arrival})
		if i > 0 && i%400 == 0 {
			withDups = append(withDups, RawPacket{Raw: p.raw, ArrivalNs: p.arrival})
			st.Duplicates++
		}
	}
	return Stream{
		Name: name, ClockRate: rate, FrameNs: frameNs,
		BaseSeq: baseSeq, BaseTick: baseTick,
		Packets: withDups, TotalSent: total,
	}
}
