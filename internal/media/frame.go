package media

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// MaxDimension is the hard limit on either image side accepted from input.
const MaxDimension = 4096

// MaxFrameBytes caps a single decoded frame's estimated RGBA footprint.
const MaxFrameBytes int64 = 16 << 20 // 16 MiB

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// FrameRef is the checksum-bearing description of one decoded source frame.
// It is the value the adapters produce and the timeline consumes; the decoded
// pixels never travel through JSON.
type FrameRef struct {
	Track       string `json:"track"`
	Sequence    int    `json:"sequence"`
	TimestampNs int64  `json:"timestamp_ns"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	SHA256      string `json:"sha256"`
	Source      string `json:"source"`
}

// Validate enforces identifier, path and size invariants shared by every
// adapter version.
func (r FrameRef) Validate() error {
	if strings.TrimSpace(r.Track) == "" {
		return NewFault(FaultInvalidManifest, StageMedia, "empty track name")
	}
	if r.Sequence < 0 {
		return NewFault(FaultInvalidManifest, StageMedia,
			"negative sequence %d", r.Sequence).WithTrack(r.Track).WithFrame(r.Sequence)
	}
	if r.TimestampNs < 0 {
		return NewFault(FaultTimeRegression, StageMedia,
			"negative timestamp %d", r.TimestampNs).WithTrack(r.Track).WithFrame(r.Sequence)
	}
	if err := SafeRelativePath(r.Source); err != nil {
		return err
	}
	if err := CheckDimensions(r.Width, r.Height); err != nil {
		return err.WithTrack(r.Track).WithFrame(r.Sequence)
	}
	if !sha256Hex.MatchString(r.SHA256) {
		return NewFault(FaultHashMismatch, StageMedia,
			"sha256 must be 64 lowercase hex characters").WithTrack(r.Track).WithFrame(r.Sequence)
	}
	return nil
}

// CheckDimensions rejects non-positive, oversized or memory-heavy frames.
func CheckDimensions(width, height int) *Fault {
	if width <= 0 || height <= 0 {
		return NewFault(FaultDimensionMismatch, StageMedia,
			"invalid dimensions %dx%d", width, height)
	}
	if width > MaxDimension || height > MaxDimension {
		f := NewFault(FaultFrameTooLarge, StageMedia,
			"dimensions %dx%d exceed limit %d", width, height, MaxDimension)
		return f.WithSpan(0, 0)
	}
	bytes := int64(width) * int64(height) * 4
	if bytes > MaxFrameBytes {
		return NewFault(FaultBudgetExceeded, StageMedia,
			"frame budget %d bytes exceeds %d", bytes, MaxFrameBytes)
	}
	return nil
}

// SafeRelativePath rejects absolute paths, parent traversal, empty segments
// and backslash tricks. It returns a clean relative slash-separated path.
func SafeRelativePath(p string) error {
	bad := func(reason string) error {
		return NewFault(FaultUnsafePath, StageMedia, "%s: %q", reason, p)
	}
	if p == "" {
		return bad("empty path")
	}
	if strings.ContainsRune(p, '\\') || strings.ContainsRune(p, 0) {
		return bad("forbidden character")
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return bad("absolute path")
	}
	// Validate the raw segments before cleaning so that "a//b", "./x" and
	// "a/./b" are rejected rather than silently normalised.
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return bad("invalid segment")
		}
	}
	clean := filepath.ToSlash(filepath.Clean(p))
	if clean == "." || strings.HasPrefix(clean, "../") || clean != p {
		return bad("path escapes bundle root")
	}
	return nil
}

// Slice is the decoded result for one frame: the reference plus the pixels
// that compose or archive will read. Image is nil for gap frames.
type Slice struct {
	Ref   FrameRef
	Image interface {
		Bounds() Rect
	}
}

// Rect mirrors image.Rectangle without importing image in this file's API.
type Rect struct{ MinX, MinY, MaxX, MaxY int }

func (r Rect) Dx() int { return r.MaxX - r.MinX }
func (r Rect) Dy() int { return r.MaxY - r.MinY }

func (r Rect) String() string {
	return fmt.Sprintf("(%d,%d)-(%d,%d)", r.MinX, r.MinY, r.MaxX, r.MaxY)
}
