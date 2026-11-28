package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Eyevinn/hls-m3u8/m3u8"

	"relayforge/internal/timebase"
)

// hlsExtInf records the exact decimal duration literal for each segment, in
// the order the media playlist declares them. Eyevinn parses EXTINF into
// float64; we re-read the literal ourselves so durations stay exact.
type hlsExtInf struct {
	literal string
	line    int
}

// scanHLS collects EXTINF literals and line numbers from raw playlist text.
// It never trusts float64 for timing.
func scanHLS(data []byte) ([]hlsExtInf, error) {
	var out []hlsExtInf
	lineNo := 0
	pending := -1 // index into out of an EXTINF awaiting its URI line
	for _, raw := range strings.Split(string(data), "\n") {
		lineNo++
		line := strings.TrimRight(raw, "\r")
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if !strings.HasPrefix(line, "#EXTINF:") {
				continue
			}
			rest := line[len("#EXTINF:"):]
			comma := strings.IndexByte(rest, ',')
			if comma < 0 {
				return nil, timebase.New(timebase.StageParse, "hls-extinf",
					"line %d: EXTINF without title separator", lineNo)
			}
			lit := strings.TrimSpace(rest[:comma])
			if lit == "" {
				return nil, timebase.New(timebase.StageParse, "hls-extinf",
					"line %d: empty EXTINF duration", lineNo)
			}
			if pending >= 0 {
				return nil, timebase.New(timebase.StageParse, "hls-truncated",
					"line %d: EXTINF at line %d is not followed by a segment URI",
					lineNo, out[pending].line).WithLocation("", "", int64(pending))
			}
			out = append(out, hlsExtInf{literal: lit, line: lineNo})
			pending = len(out) - 1
			continue
		}
		// A URI line without a preceding EXTINF means the playlist was cut
		// mid-segment. Accepting it would silently shorten the timeline.
		if pending < 0 {
			return nil, timebase.New(timebase.StageParse, "hls-truncated",
				"line %d: segment URI %q has no preceding EXTINF", lineNo, line).
				WithLocation("", "", int64(len(out)))
		}
		pending = -1
	}
	if pending >= 0 {
		return nil, timebase.New(timebase.StageParse, "hls-truncated",
			"playlist ends with an EXTINF at line %d that has no segment URI", out[pending].line).
			WithLocation("", "", int64(pending))
	}
	return out, nil
}

// HLSOptions controls HLS normalization.
type HLSOptions struct {
	// DefaultRenditionID is used when a media playlist is parsed on its own.
	DefaultRenditionID string
	// DefaultTrack is "video" unless caller knows it is audio.
	DefaultTrack string
	Limits       Limits
}

// HLSResult is the normalized output of one HLS entry playlist.
type HLSResult struct {
	Master     bool        `json:"master"`
	Renditions []Rendition `json:"renditions"`
	// Warnings are recoverable per-rendition problems: the rendition is
	// dropped or marked, but other renditions stay usable.
	Warnings []*timebase.Fault `json:"warnings,omitempty"`
}

// ParseHLSFile parses an HLS master or media playlist from the local bundle.
// root is the bundle root; relPath is the slash-separated path of the entry
// playlist relative to root.
func ParseHLSFile(root, relPath string, opts HLSOptions) (*HLSResult, error) {
	lim := opts.Limits.clamp()
	joined, abs, err := SecurePath(root, "", relPath)
	if err != nil {
		return nil, err
	}
	data, err := readBounded(abs, lim.ManifestBytes)
	if err != nil {
		return nil, err
	}
	return ParseHLSBytes(root, joined, data, opts)
}

// ParseHLSBytes parses already-read playlist bytes. joinedPath is the
// bundle-relative path used to resolve child media playlists.
func ParseHLSBytes(root, joinedPath string, data []byte, opts HLSOptions) (*HLSResult, error) {
	lim := opts.Limits.clamp()
	playlist, listType, err := m3u8.Decode(*bytes.NewBuffer(data), false)
	if err != nil {
		return nil, timebase.Wrap(err, timebase.StageParse, "hls-decode", "decode %s", joinedPath)
	}
	switch listType {
	case m3u8.MASTER:
		master, ok := playlist.(*m3u8.MasterPlaylist)
		if !ok {
			return nil, timebase.New(timebase.StageParse, "hls-decode", "%s: master playlist typed as %T", joinedPath, playlist)
		}
		return parseHLSMaster(root, joinedPath, master, lim)
	case m3u8.MEDIA:
		media, ok := playlist.(*m3u8.MediaPlaylist)
		if !ok {
			return nil, timebase.New(timebase.StageParse, "hls-decode", "%s: media playlist typed as %T", joinedPath, playlist)
		}
		rend, faults, err := normalizeHLSMedia(joinedPath, data, media,
			opts.DefaultRenditionID, opts.DefaultTrack, lim)
		if err != nil {
			return nil, err
		}
		return &HLSResult{Renditions: []Rendition{rend}, Warnings: faults}, nil
	default:
		return nil, timebase.New(timebase.StageParse, "hls-decode", "%s: unrecognized playlist type", joinedPath)
	}
}

func parseHLSMaster(root, joinedPath string, master *m3u8.MasterPlaylist, lim Limits) (*HLSResult, error) {
	if len(master.Variants) == 0 {
		return nil, timebase.New(timebase.StageParse, "hls-master-empty", "%s: no variants", joinedPath)
	}
	total := len(master.Variants) + len(master.GetAllAlternatives())
	if total > lim.Renditions {
		return nil, timebase.New(timebase.StageParse, "hls-renditions-limit",
			"%s: %d renditions exceeds limit %d", joinedPath, total, lim.Renditions)
	}
	res := &HLSResult{Master: true}
	seenURI := map[string]bool{}
	for i, variant := range master.Variants {
		id := variant.StableVariantId
		if id == "" {
			id = fmt.Sprintf("v%d", i)
		}
		if seenURI[variant.URI] {
			return nil, timebase.New(timebase.StageParse, "hls-variant-duplicate",
				"%s: variant URI %q appears twice", joinedPath, variant.URI)
		}
		seenURI[variant.URI] = true
		rend, faults, err := loadHLSChild(root, joinedPath, variant.URI, id, TrackVideo, lim)
		if err != nil {
			// One broken variant is quarantined so the remaining renditions
			// still produce a usable catalog; path escapes stay fatal.
			if isFatalPathFault(err) {
				return nil, err
			}
			res.Warnings = append(res.Warnings, errFault(err, TrackVideo, id))
			continue
		}
		rend.Codecs = variant.Codecs
		rend.Bandwidth = int64(variant.Bandwidth)
		rend.Resolution = variant.Resolution
		if variant.Resolution != "" {
			rend.Name = variant.Resolution
		} else {
			rend.Name = id
		}
		res.Renditions = append(res.Renditions, rend)
		res.Warnings = append(res.Warnings, faults...)
	}
	for _, alt := range master.GetAllAlternatives() {
		if alt.Type != "AUDIO" || alt.URI == "" {
			continue
		}
		id := alt.StableRenditionId
		if id == "" {
			id = "audio-" + alt.GroupId
			if alt.Name != "" {
				id += "-" + alt.Name
			}
		}
		rend, faults, err := loadHLSChild(root, joinedPath, alt.URI, id, TrackAudio, lim)
		if err != nil {
			// A path escape is never recoverable: accepting the rest would
			// normalize a manifest that points outside the bundle.
			if isFatalPathFault(err) {
				return nil, err
			}
			// Any other audio failure is a recovery case: keep the video
			// renditions and report the audio fault.
			res.Warnings = append(res.Warnings, errFault(err, TrackAudio, id))
			continue
		}
		rend.Language = alt.Language
		rend.Name = alt.Name
		if rend.Name == "" {
			rend.Name = id
		}
		res.Renditions = append(res.Renditions, rend)
		res.Warnings = append(res.Warnings, faults...)
	}
	if len(res.Renditions) == 0 {
		return nil, timebase.New(timebase.StageParse, "hls-master-empty", "%s: no readable rendition", joinedPath)
	}
	return res, nil
}

func loadHLSChild(root, baseRel, ref, id, track string, lim Limits) (Rendition, []*timebase.Fault, error) {
	joined, abs, err := SecurePath(root, baseRel, ref)
	if err != nil {
		return Rendition{}, nil, err
	}
	data, err := readBounded(abs, lim.ManifestBytes)
	if err != nil {
		return Rendition{}, nil, err
	}
	media, ltype, err := m3u8.Decode(*bytes.NewBuffer(data), false)
	if err != nil {
		return Rendition{}, nil, timebase.Wrap(err, timebase.StageParse, "hls-decode", "decode %s", joined)
	}
	mp, ok := media.(*m3u8.MediaPlaylist)
	if !ok || ltype != m3u8.MEDIA {
		return Rendition{}, nil, timebase.New(timebase.StageParse, "hls-child-not-media",
			"%s references %q which is not a media playlist", baseRel, ref)
	}
	return normalizeHLSMedia(joined, data, mp, id, track, lim)
}

// isFatalPathFault reports whether err is a confinement violation. These are
// rejected outright rather than quarantined.
func isFatalPathFault(err error) bool {
	var f *timebase.Fault
	return errors.As(err, &f) && strings.HasPrefix(f.Code, "path-")
}

func errFault(err error, track, rendition string) *timebase.Fault {
	if f, ok := err.(*timebase.Fault); ok {
		return f.WithLocation(track, rendition, 0)
	}
	return timebase.Wrap(err, timebase.StageParse, "hls-child", "load rendition").WithLocation(track, rendition, 0)
}

// normalizeHLSMedia converts an Eyevinn media playlist into our Segment list.
// It re-derives each duration from the exact EXTINF literal and builds a
// cumulative integer timeline starting at zero.
func normalizeHLSMedia(source string, data []byte, media *m3u8.MediaPlaylist, id, track string, lim Limits) (Rendition, []*timebase.Fault, error) {
	if id == "" {
		id = strings.TrimSuffix(strings.TrimSuffix(source, ".m3u8"), ".m3u")
		id = strings.ReplaceAll(id, "/", "-")
	}
	if track == "" {
		track = TrackVideo
	}
	rend := Rendition{ID: id, Name: id, Track: track, Kind: KindHLS, Source: source}
	extinf, err := scanHLS(data)
	if err != nil {
		return rend, nil, enrichFault(err, track, id, 0)
	}
	segments := media.GetAllSegments()
	if len(extinf) != len(segments) {
		return rend, nil, timebase.New(timebase.StageParse, "hls-extinf-count",
			"%s: %d EXTINF tags but %d parsed segments (truncated playlist?)",
			source, len(extinf), len(segments))
	}
	if len(segments) > lim.Segments {
		return rend, nil, timebase.New(timebase.StageParse, "hls-segments-limit",
			"%s: %d segments exceeds limit %d", source, len(segments), lim.Segments)
	}
	var warnings []*timebase.Fault
	var cursor timebase.Instant
	// HLS numbers segments implicitly. A repeated reference to the same media
	// range therefore collides with an already-used sequence number; the
	// duplicate is quarantined while the remaining timeline is preserved.
	seenRef := make(map[string]int64, len(segments))
	for i, seg := range segments {
		number := int64(seg.SeqId)
		refKey := fmt.Sprintf("%s@%d/%d", seg.URI, seg.Offset, seg.Limit)
		uri, err := LexicalRel(source, seg.URI)
		if err != nil {
			return rend, nil, enrichFault(err, track, id, number)
		}
		dur, err := timebase.ParseDecimalSeconds(extinf[i].literal)
		if err != nil {
			return rend, nil, enrichFault(err, track, id, number)
		}
		if dur <= 0 {
			return rend, nil, timebase.New(timebase.StageParse, "hls-duration-invalid",
				"%s: segment %d has non-positive duration %q", source, number, extinf[i].literal).
				WithLocation(track, id, number)
		}
		var br *Byterange
		if seg.Limit > 0 {
			br = &Byterange{Offset: seg.Offset, Length: seg.Limit}
		}
		item := Segment{Number: number, Start: cursor, Duration: dur, URI: uri, Byterange: br}
		if prev, dup := seenRef[refKey]; dup {
			// Quarantine the duplicate reference, but keep its duration as an
			// empty slot so the remaining timeline is not compressed.
			item.Missing = true
			warnings = append(warnings, timebase.New(timebase.StageParse, "hls-seq-duplicate",
				"%s: segment %d repeats media reference %s first used by segment %d",
				source, number, seg.URI, prev).WithLocation(track, id, number))
		} else {
			seenRef[refKey] = number
		}
		rend.Segments = append(rend.Segments, item)
		cursor += timebase.Instant(dur)
	}
	if len(rend.Segments) == 0 {
		return rend, warnings, timebase.New(timebase.StageParse, "hls-empty",
			"%s: no usable segments", source).WithLocation(track, id, 0)
	}
	return rend, warnings, nil
}

// enrichFault attaches location to a *timebase.Fault produced by timebase.
func enrichFault(err error, track, rendition string, seg int64) error {
	if f, ok := err.(*timebase.Fault); ok {
		return f.WithLocation(track, rendition, seg)
	}
	return err
}

// hlsDecimal renders a nanosecond duration as an exact HLS EXTINF literal.
func hlsDecimal(d timebase.Duration) string {
	return strconv.FormatFloat(float64(d)/1e9, 'f', 9, 64)
}
