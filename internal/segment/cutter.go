// Package segment cuts the media timeline into segments that always begin on a
// video keyframe and respect the configured maximum duration. A trailing range
// without a following keyframe becomes a truncated segment that is still
// decodable, or causes an explicit failure when it cannot be decoded at all.
package segment

import (
	"errors"
	"fmt"
	"time"

	"archivectl/internal/clock"
	"archivectl/internal/media"
)

// ErrNoKeyframe reports that no decodable range could be produced.
var ErrNoKeyframe = errors.New("segment: no keyframe available to start a segment")

// Config bounds segment lengths.
type Config struct {
	Min time.Duration
	Max time.Duration
}

// DefaultConfig uses the documented 2 to 10 second range.
func DefaultConfig() Config { return Config{Min: 2 * time.Second, Max: 10 * time.Second} }

// Validate checks the configured range.
func (c Config) Validate() error {
	if c.Max < c.Min {
		return fmt.Errorf("segment: max duration %v below min %v", c.Max, c.Min)
	}
	if c.Max > time.Hour {
		return fmt.Errorf("segment: max duration %v unreasonably large", c.Max)
	}
	return nil
}

// Cutter converts keyframe information into segment ranges.
type Cutter struct {
	cfg      Config
	tl       *clock.Timeline
	ssrc     uint32
	segs     []media.Segment
	startIdx int
	startUS  int64
	lastIdx  int
	lastUS   int64
	open     bool
	overrun  bool
}

// New creates a cutter using the video stream's unified timestamps.
func New(cfg Config, tl *clock.Timeline, videoSSRC uint32) *Cutter {
	if cfg.Min <= 0 {
		cfg.Min = time.Second
	}
	if cfg.Max <= 0 {
		cfg.Max = 10 * time.Second
	}
	if cfg.Max < cfg.Min {
		cfg.Max = cfg.Min
	}
	return &Cutter{cfg: cfg, tl: tl, ssrc: videoSSRC, startIdx: -1, lastIdx: -1}
}

// Push feeds the next video element in decode order.
func (c *Cutter) Push(v media.VideoElement) {
	if !c.open {
		if !v.Keyframe {
			return
		}
		c.open = true
		c.startIdx = v.Index
		c.startUS = v.PTS
		c.lastIdx = v.Index
		c.lastUS = v.PTS
		c.overrun = false
		return
	}
	dur := time.Duration(v.PTS-c.startUS) * time.Microsecond
	if v.Keyframe && dur >= c.cfg.Min {
		c.close(v.Index, v.PTS)
		c.startIdx = v.Index
		c.startUS = v.PTS
		c.overrun = false
	}
	if !v.Keyframe && dur > c.cfg.Max {
		c.overrun = true
	}
	c.lastIdx = v.Index
	c.lastUS = v.PTS
}

func (c *Cutter) close(toIdx int, toUS int64) {
	if toIdx <= c.startIdx {
		return
	}
	c.segs = append(c.segs, media.Segment{
		Index:        len(c.segs),
		FromUS:       c.startUS,
		ToUS:         toUS,
		FromVideoIdx: c.startIdx,
		ToVideoIdx:   toIdx - 1,
		Uncertain:    c.uncertain(c.startUS, toUS),
	})
}

func (c *Cutter) uncertain(us ...int64) bool {
	if c.tl == nil {
		return false
	}
	for _, u := range us {
		if c.tl.IsUncertain(u) {
			return true
		}
	}
	return false
}

// Finish closes the trailing range with the truncation marker.
func (c *Cutter) Finish() ([]media.Segment, error) {
	if !c.open {
		return nil, ErrNoKeyframe
	}
	if c.lastIdx > c.startIdx {
		reason := "end of input before next keyframe"
		if c.overrun {
			reason = "no keyframe within maximum duration"
		}
		c.segs = append(c.segs, media.Segment{
			Index:        len(c.segs),
			FromUS:       c.startUS,
			ToUS:         c.lastUS,
			FromVideoIdx: c.startIdx,
			ToVideoIdx:   c.lastIdx,
			Truncated:    true,
			TruncReason:  reason,
			Uncertain:    c.uncertain(c.startUS, c.lastUS),
		})
	}
	if len(c.segs) == 0 {
		return nil, ErrNoKeyframe
	}
	return append([]media.Segment(nil), c.segs...), nil
}

// Segments returns a copy of the closed segments.
func (c *Cutter) Segments() []media.Segment { return append([]media.Segment(nil), c.segs...) }
