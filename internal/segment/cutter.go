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

// TruncMaxDuration marks a segment closed because a keyframe did not arrive
// within the configured maximum duration.
const TruncMaxDuration = "no keyframe within maximum duration"

// TruncEndOfInput marks the final range when the input ends without a closing
// keyframe.
const TruncEndOfInput = "end of input before next keyframe"

// Config bounds segment lengths.
type Config struct {
	Min time.Duration
	Max time.Duration
}

// DefaultConfig uses the documented 2 to 10 second range.
func DefaultConfig() Config { return Config{Min: 2 * time.Second, Max: 10 * time.Second} }

// Validate checks the configured range.
func (c Config) Validate() error {
	if c.Min <= 0 || c.Max <= 0 {
		return fmt.Errorf("segment: durations must be positive")
	}
	if c.Max < c.Min {
		return fmt.Errorf("segment: max duration %v below min %v", c.Max, c.Min)
	}
	if c.Min < 2*time.Second || c.Max > 10*time.Second {
		return fmt.Errorf("segment: range %v..%v outside 2s..10s", c.Min, c.Max)
	}
	return nil
}

// Cutter converts keyframe information into segment ranges as elements stream
// in. Closed segments are returned from Push so the caller can encode them
// immediately and release their frames, keeping memory independent of the
// source length.
type Cutter struct {
	cfg      Config
	tl       *clock.Timeline
	ssrc     uint32
	nextIdx  int
	startIdx int
	startUS  int64
	lastIdx  int
	lastUS   int64
	lastDur  int64
	open     bool
	overrun  bool
	// pendingKey remembers the best keyframe at or beyond the minimum
	// duration. The segment closes there once a later keyframe would push the
	// duration past the maximum, which keeps segments close to Max without
	// knowing the future.
	pendingKey    bool
	pendingKeyIdx int
	pendingKeyUS  int64
}

// New creates a cutter using the video stream's unified timestamps.
func New(cfg Config, tl *clock.Timeline, videoSSRC uint32) *Cutter {
	if cfg.Min <= 0 {
		cfg.Min = 2 * time.Second
	}
	if cfg.Max < cfg.Min {
		cfg.Max = cfg.Min
	}
	return &Cutter{cfg: cfg, tl: tl, ssrc: videoSSRC, startIdx: -1, lastIdx: -1}
}

// Push feeds the next video element in decode order and returns any segments
// that this element closed.
func (c *Cutter) Push(v media.VideoElement) []media.Segment {
	if !c.open {
		if !v.Keyframe {
			return nil
		}
		c.begin(v)
		return nil
	}
	dur := time.Duration(v.PTS-c.startUS) * time.Microsecond

	if v.Keyframe && dur >= c.cfg.Min {
		// If this keyframe would overrun the maximum and a better candidate is
		// already pending, close at the pending keyframe and restart there.
		if dur > c.cfg.Max && c.pendingKey {
			boundaryIdx, boundaryUS := c.pendingKeyIdx, c.pendingKeyUS
			closed := c.close(boundaryIdx, boundaryUS, false, "")
			// Rewind the open segment to the chosen boundary, then treat the
			// current keyframe as the first candidate of the new segment.
			c.open = true
			c.overrun = false
			c.startIdx = boundaryIdx
			c.startUS = boundaryUS
			c.pendingKey = true
			c.pendingKeyIdx = v.Index
			c.pendingKeyUS = v.PTS
			c.lastIdx = v.Index
			c.lastUS = v.PTS
			return closed
		}
		c.pendingKey = true
		c.pendingKeyIdx = v.Index
		c.pendingKeyUS = v.PTS
	}
	// A long run without a keyframe is cut at the maximum duration to keep the
	// contract; the next segment still starts on a keyframe.
	if dur > c.cfg.Max && !c.pendingKey && c.lastIdx >= c.startIdx {
		closed := c.close(c.lastIdx+1, c.lastUS, true, TruncMaxDuration)
		c.open = false
		c.overrun = true
		return closed
	}
	c.lastIdx = v.Index
	c.lastUS = v.PTS
	if v.PTS > c.startUS {
		c.lastDur = v.PTS - c.startUS
	}
	return nil
}

func (c *Cutter) begin(v media.VideoElement) {
	c.open = true
	c.overrun = false
	c.startIdx = v.Index
	c.startUS = v.PTS
	c.lastIdx = v.Index
	c.lastUS = v.PTS
	c.lastDur = 0
	c.pendingKey = false
}

func (c *Cutter) close(toIdxExclusive int, toUS int64, truncated bool, reason string) []media.Segment {
	if toIdxExclusive <= c.startIdx {
		return nil
	}
	end := toUS
	if end <= c.startUS {
		end = c.startUS + 1
	}
	seg := media.Segment{
		Index:        c.nextIdx,
		FromUS:       c.startUS,
		ToUS:         end,
		FromVideoIdx: c.startIdx,
		ToVideoIdx:   toIdxExclusive - 1,
		Truncated:    truncated,
		TruncReason:  reason,
		Uncertain:    c.uncertain(c.startUS, end),
	}
	c.nextIdx++
	return []media.Segment{seg}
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

// Finish closes the trailing range.
func (c *Cutter) Finish() ([]media.Segment, error) {
	if c.nextIdx == 0 && !c.open {
		return nil, ErrNoKeyframe
	}
	if !c.open {
		return nil, nil
	}
	if c.lastIdx < c.startIdx {
		return nil, ErrNoKeyframe
	}
	if c.pendingKey && c.pendingKeyIdx > c.startIdx {
		// Prefer the pending keyframe so the trailing range stays within Max.
		closed := c.close(c.pendingKeyIdx, c.pendingKeyUS, false, "")
		c.startIdx = c.pendingKeyIdx
		c.startUS = c.pendingKeyUS
		if c.lastIdx <= c.startIdx {
			c.open = false
			return closed, nil
		}
		tail := media.Segment{
			Index:        c.nextIdx,
			FromUS:       c.startUS,
			ToUS:         c.lastUS,
			FromVideoIdx: c.startIdx,
			ToVideoIdx:   c.lastIdx,
			Truncated:    true,
			TruncReason:  TruncEndOfInput,
			Uncertain:    c.uncertain(c.startUS, c.lastUS),
		}
		c.nextIdx++
		if tail.ToUS <= tail.FromUS {
			tail.ToUS = tail.FromUS + 1
		}
		c.open = false
		return append(closed, tail), nil
	}
	reason := TruncEndOfInput
	if c.overrun {
		reason = TruncMaxDuration
	}
	seg := media.Segment{
		Index:        c.nextIdx,
		FromUS:       c.startUS,
		ToUS:         c.lastUS,
		FromVideoIdx: c.startIdx,
		ToVideoIdx:   c.lastIdx,
		Truncated:    true,
		TruncReason:  reason,
		Uncertain:    c.uncertain(c.startUS, c.lastUS),
	}
	c.nextIdx++
	c.open = false
	if seg.ToUS <= seg.FromUS {
		seg.ToUS = seg.FromUS + 1
	}
	return []media.Segment{seg}, nil
}

// NextIndex returns the index the next closed segment will receive.
func (c *Cutter) NextIndex() int { return c.nextIdx }

// Open reports whether a segment is currently open.
func (c *Cutter) Open() bool { return c.open }

// StartUS returns the unified start time of the open segment.
func (c *Cutter) StartUS() int64 { return c.startUS }

// StartIdx returns the first video index of the open segment.
func (c *Cutter) StartIdx() int { return c.startIdx }

// NextIndexFrameStart returns the first video index that could still belong to
// a segment not yet closed. After a maximum-duration cut the next segment
// begins at the frame that triggered it; otherwise it begins at the keyframe
// after the last closed segment.
func (c *Cutter) NextIndexFrameStart() int {
	if c.open {
		return c.startIdx
	}
	return c.lastIdx + 1
}
