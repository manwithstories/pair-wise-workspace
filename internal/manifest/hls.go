// Package manifest renders the aligned segment plan into deterministic
// HLS master and media playlists via github.com/Eyevinn/hls-m3u8.
package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/Eyevinn/hls-m3u8/m3u8"

	"mediasync/internal/align"
	"mediasync/internal/timebase"
)

// RenditionConfig describes one media playlist in the master manifest.
type RenditionConfig struct {
	Name      string
	Bandwidth uint32
	Codecs    string
	Resolution string
}

// Bundle is the complete, file-ready manifest set keyed by file name.
type Bundle struct {
	Master string
	Media  map[string]string
}

// FileNames returns every output file name in stable lexicographic order.
// The master playlist lives in the same map as the media playlists.
func (b *Bundle) FileNames() []string {
	names := make([]string, 0, len(b.Media))
	for name := range b.Media {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Build generates a VOD master playlist plus one media playlist per
// rendition. Every rendition shares the identical aligned segment plan, so
// all segment boundaries line up across bitrates.
func Build(plan *align.Plan, renditions []RenditionConfig) (*Bundle, error) {
	if plan == nil || len(plan.Segments) == 0 {
		return nil, fmt.Errorf("manifest: empty alignment plan")
	}
	if len(renditions) == 0 {
		return nil, fmt.Errorf("manifest: no renditions configured")
	}
	master := m3u8.NewMasterPlaylist()
	bundle := &Bundle{Master: "master.m3u8", Media: map[string]string{}}

	// Target duration is the longest segment in whole seconds, rounded up so
	// every EXTINF stays within the declared target duration.
	var targetTicks int64
	for _, s := range plan.Segments {
		if d := s.EndTick - s.StartTick; d > targetTicks {
			targetTicks = d
		}
	}
	targetDur := uint((targetTicks + timebase.TicksPerSecond - 1) / timebase.TicksPerSecond)

	for _, rc := range renditions {
		mediaName := rc.Name + ".m3u8"
		mp, err := m3u8.NewMediaPlaylist(0, uint(len(plan.Segments)))
		if err != nil {
			return nil, err
		}
		mp.TargetDuration = targetDur
		mp.MediaType = m3u8.VOD
		mp.SeqNo = 0
		for _, seg := range plan.Segments {
			durTicks := seg.EndTick - seg.StartTick
			uri := fmt.Sprintf("%s/seg-%05d.m4s", rc.Name, seg.Index)
			if err := mp.Append(uri, timebase.FloatSeconds(durTicks), ""); err != nil {
				return nil, err
			}
		}
		mp.Close()
		bundle.Media[mediaName] = mp.String()
		master.Append(mediaName, mp, m3u8.VariantParams{
			Bandwidth:  rc.Bandwidth,
			Codecs:     rc.Codecs,
			Resolution: rc.Resolution,
			Name:       rc.Name,
		})
	}
	bundle.Media[bundle.Master] = master.String()
	return bundle, nil
}

// SHA256 returns the hex sha256 of a manifest's rendered text.
func SHA256(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// BundleDigest hashes the master and every media playlist in stable order
// so two identical runs produce one identical digest string.
func BundleDigest(b *Bundle) string {
	var buf bytes.Buffer
	for _, name := range b.FileNames() {
		buf.WriteString(name)
		buf.WriteByte(0)
		buf.WriteString(b.Media[name])
		buf.WriteByte(0)
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:])
}
