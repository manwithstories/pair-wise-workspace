package demo

import (
	"fmt"
	"strings"
)

// HLS generation. Media playlists live next to the master, so their child
// references are bare file names; segment references climb one level to the
// shared segments tree. All durations are written as exact literals.

func (b *Bundle) writeHLS(spec Spec) error {
	videoNames, audioNames := b.splitNames()
	for _, name := range append(append([]string{}, videoNames...), audioNames...) {
		body := hlsMediaPlaylist(name, spec)
		if err := b.write("hls/"+name+".m3u8", []byte(body)); err != nil {
			return err
		}
	}
	master := hlsMaster(videoNames, audioNames)
	return b.write(b.EntryHLS, []byte(master))
}

func (b *Bundle) splitNames() (video, audio []string) {
	for _, name := range b.Renditions {
		if trackFor(name) == "audio" {
			audio = append(audio, name)
			continue
		}
		video = append(video, name)
	}
	return video, audio
}

func hlsMediaPlaylist(name string, spec Spec) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n")
	// 6.006 s rounds up to 7.
	b.WriteString("#EXT-X-TARGETDURATION:7\n")
	b.WriteString("#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	for n := 0; n < spec.Segments; n++ {
		fmt.Fprintf(&b, "#EXTINF:%s,\n../segments/%s/seg-%05d.m4s\n", hlsDuration(), name, n)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

// hlsDuration is the exact EXTINF literal for one slot.
func hlsDuration() string { return "6.006" }

func hlsMaster(videoNames, audioNames []string) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-INDEPENDENT-SEGMENTS\n")
	group := "aud"
	for _, name := range audioNames {
		fmt.Fprintf(&b, "#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=%q,NAME=%q,LANGUAGE=%q,DEFAULT=YES,URI=%q,STABLE-RENDITION-ID=%q\n",
			group, "main", "en", name+".m3u8", name)
	}
	for _, name := range videoNames {
		bw := bandwidthFor(name)
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d,RESOLUTION=%s,CODECS=%q,STABLE-VARIANT-ID=%q",
			bw, bw*8/10, resolutionFor(name), "avc1.4d401f,mp4a.40.2", name)
		if len(audioNames) > 0 {
			fmt.Fprintf(&b, ",AUDIO=%q", group)
		}
		fmt.Fprintf(&b, "\n%s.m3u8\n", name)
	}
	return b.String()
}
