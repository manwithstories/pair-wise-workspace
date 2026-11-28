package demux

import "encoding/json"

func parseFrameSidecar(p []byte) (FrameSidecar, error) {
	var fs FrameSidecar
	err := json.Unmarshal(p, &fs)
	return fs, err
}

func parseAudioSidecar(p []byte) (AudioSidecar, error) {
	var as AudioSidecar
	err := json.Unmarshal(p, &as)
	return as, err
}
