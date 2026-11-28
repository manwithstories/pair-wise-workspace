package ebml

import (
	"strings"
)

// parseInfo decodes the Segment Info element.
func (s *scanner) parseInfo(el Element) {
	info := Info{TimecodeScale: 1_000_000}
	end := el.DataOffset + el.Size
	pos := el.DataOffset
	for pos < end {
		child, err := s.r.ElementAt(pos, end)
		if err != nil || child.Unknown {
			break
		}
		childEnd := child.DataOffset + child.Size
		if childEnd > end {
			break
		}
		switch child.ID {
		case IDTimecodeScale:
			if b, err := s.r.ReadAt(child.DataOffset, child.Size); err == nil {
				if v, ok := uintValue(b); ok && v > 0 && v <= 1_000_000_000 {
					info.TimecodeScale = v
				}
			}
		case IDDuration:
			if b, err := s.r.ReadAt(child.DataOffset, child.Size); err == nil {
				if v, ok := floatValue(b); ok && v > 0 {
					info.Duration = v
					info.HasDuration = true
				}
			}
		case IDMuxingApp:
			if b, err := s.r.ReadAt(child.DataOffset, child.Size); err == nil {
				info.MuxingApp = trimString(b)
			}
		case IDWritingApp:
			if b, err := s.r.ReadAt(child.DataOffset, child.Size); err == nil {
				info.WritingApp = trimString(b)
			}
		}
		pos = childEnd
	}
	s.sum.Info = info
	s.sum.HaveInfo = true
	if s.sink.OnInfo != nil {
		_ = s.sink.OnInfo(info)
	}
}

// parseTracks decodes all TrackEntry elements.
func (s *scanner) parseTracks(el Element) {
	end := el.DataOffset + el.Size
	pos := el.DataOffset
	for pos < end {
		child, err := s.r.ElementAt(pos, end)
		if err != nil || child.Unknown {
			break
		}
		childEnd := child.DataOffset + child.Size
		if childEnd > end {
			break
		}
		if child.ID == IDTrackEntry {
			tr, ok := s.parseTrackEntry(child)
			if ok {
				s.sum.Tracks = append(s.sum.Tracks, tr)
				if s.sink.OnTrack != nil {
					_ = s.sink.OnTrack(tr)
				}
			}
		}
		pos = childEnd
	}
	if len(s.sum.Tracks) == 0 {
		s.record("missing_metadata", 0, -1, el.Offset, "tracks element declares no track", false)
	}
}

func (s *scanner) parseTrackEntry(el Element) (Track, bool) {
	tr := Track{}
	end := el.DataOffset + el.Size
	pos := el.DataOffset
	for pos < end {
		child, err := s.r.ElementAt(pos, end)
		if err != nil || child.Unknown {
			break
		}
		childEnd := child.DataOffset + child.Size
		if childEnd > end {
			break
		}
		switch child.ID {
		case IDTrackNumber:
			if v, ok := s.childUint(child); ok {
				tr.Number = v
			}
		case IDTrackUID:
			if v, ok := s.childUint(child); ok {
				tr.UID = v
			}
		case IDTrackType:
			if v, ok := s.childUint(child); ok && v <= 255 {
				tr.Type = uint8(v)
			}
		case IDCodecID:
			if b, err := s.r.ReadAt(child.DataOffset, child.Size); err == nil {
				tr.CodecID = trimString(b)
			}
		case IDName:
			if b, err := s.r.ReadAt(child.DataOffset, child.Size); err == nil {
				tr.Name = trimString(b)
			}
		case IDLanguage:
			if b, err := s.r.ReadAt(child.DataOffset, child.Size); err == nil {
				tr.Language = trimString(b)
			}
		case IDDefaultDur:
			if v, ok := s.childUint(child); ok {
				tr.DefaultDuration = v
			}
		case IDAudio:
			s.parseAudio(child, &tr)
		case IDVideo:
			s.parseVideo(child, &tr)
		}
		pos = childEnd
	}
	if tr.Number == 0 {
		s.record("missing_metadata", 0, -1, el.Offset, "track entry without track number", false)
		return tr, false
	}
	return tr, true
}

func (s *scanner) parseAudio(el Element, tr *Track) {
	end := el.DataOffset + el.Size
	pos := el.DataOffset
	for pos < end {
		child, err := s.r.ElementAt(pos, end)
		if err != nil || child.Unknown {
			return
		}
		childEnd := child.DataOffset + child.Size
		if childEnd > end {
			return
		}
		switch child.ID {
		case IDSampleRate:
			if b, err := s.r.ReadAt(child.DataOffset, child.Size); err == nil {
				if v, ok := floatValue(b); ok && v > 0 && v <= 768_000 {
					tr.SampleRate = v
				}
			}
		case IDChannels:
			if v, ok := s.childUint(child); ok && v <= 64 {
				tr.Channels = v
			}
		}
		pos = childEnd
	}
}

func (s *scanner) parseVideo(el Element, tr *Track) {
	end := el.DataOffset + el.Size
	pos := el.DataOffset
	for pos < end {
		child, err := s.r.ElementAt(pos, end)
		if err != nil || child.Unknown {
			return
		}
		childEnd := child.DataOffset + child.Size
		if childEnd > end {
			return
		}
		switch child.ID {
		case IDPixelWidth:
			if v, ok := s.childUint(child); ok && v <= 16384 {
				tr.Width = v
			}
		case IDPixelHeight:
			if v, ok := s.childUint(child); ok && v <= 16384 {
				tr.Height = v
			}
		}
		pos = childEnd
	}
}

func (s *scanner) childUint(el Element) (uint64, bool) {
	b, err := s.r.ReadAt(el.DataOffset, el.Size)
	if err != nil {
		return 0, false
	}
	return uintValue(b)
}

func trimString(b []byte) string {
	return strings.TrimRight(string(b), "\x00")
}
