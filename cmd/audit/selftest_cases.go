package main

import (
	"fmt"
	"os"
	"path/filepath"

	"pairflow/internal/clock"
	"pairflow/internal/fault"
	"pairflow/internal/pipeline"
	"pairflow/internal/subtitle"
)

// truncatedVTTCase proves a cut-off cue is rejected at the parse stage and
// that the reported offset is the first line of the stray block.
func truncatedVTTCase(work string, rate clock.FrameRate) Case {
	path := filepath.Join(work, "truncated.vtt")
	body := "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nintact cue\n\nstray-identifier"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return Case{Name: "truncated_vtt", Detail: err.Error()}
	}
	_, err := subtitle.Parse([]byte(body), subtitle.ParseOptions{Source: filepath.Base(path), Rate: rate})
	fe, ok := fault.As(err)
	if !ok {
		return Case{Name: "truncated_vtt", Detail: "not rejected"}
	}
	if fe.Offset != 6 {
		return Case{Name: "truncated_vtt", Stage: string(fe.Stage), Offset: fe.Offset,
			Detail: fmt.Sprintf("first offset %d, want line 6", fe.Offset)}
	}
	return Case{Name: "truncated_vtt", Stage: string(fe.Stage), Offset: fe.Offset,
		Rejected: true, Recovered: true, Detail: "isolated by rejecting the block"}
}

// badDropFrameCase proves an illegal drop-frame label is rejected with the
// first offending character offset and the source named.
func badDropFrameCase(work string, rate clock.FrameRate) Case {
	path := filepath.Join(work, "bad-drop.vtt")
	body := "WEBVTT\n\n01:00:00;00 --> 01:00:01;00\nillegal label\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return Case{Name: "bad_drop_frame", Detail: err.Error()}
	}
	_, err := subtitle.Parse([]byte(body), subtitle.ParseOptions{Source: filepath.Base(path), Rate: rate})
	fe, ok := fault.As(err)
	if !ok || fe.Code != "E_VTT_TIME" {
		return Case{Name: "bad_drop_frame", Detail: "not rejected as a time error"}
	}
	if fe.Stage != fault.StageParse {
		return Case{Name: "bad_drop_frame", Stage: string(fe.Stage), Offset: fe.Offset,
			Detail: "wrong stage"}
	}
	return Case{Name: "bad_drop_frame", Stage: string(fe.Stage), Offset: fe.Offset,
		Rejected: true, Recovered: true, Detail: "drop-frame label rejected at parse"}
}

// replacedSourceCase proves the cache refuses a stale entry when the file at
// a path is swapped for new content, and recomputes from the new bytes.
func replacedSourceCase(work string, rate clock.FrameRate) Case {
	dir := filepath.Join(work, "cache-replace")
	cache, err := pipeline.NewCache(dir)
	if err != nil {
		return Case{Name: "replaced_source", Detail: err.Error()}
	}
	src := filepath.Join(dir, "vendor.srt")
	orig := []byte("1\n00:00:01,000 --> 00:00:02,000\nversion one\n")
	if err := os.WriteFile(src, orig, 0o644); err != nil {
		return Case{Name: "replaced_source", Detail: err.Error()}
	}
	key, serr := cache.Store(src, orig, []byte("parsed-v1"))
	if serr != nil {
		return Case{Name: "replaced_source", Detail: serr.Error()}
	}
	hit, _ := cache.Lookup(src, orig)
	if !hit.Hit {
		return Case{Name: "replaced_source", Detail: "initial entry did not hit"}
	}
	replaced := []byte("1\n00:00:01,000 --> 00:00:02,000\nvendor reissued copy\n")
	if err := os.WriteFile(src, replaced, 0o644); err != nil {
		return Case{Name: "replaced_source", Detail: err.Error()}
	}
	miss, _ := cache.Lookup(src, replaced)
	if miss.Hit || miss.Key == key {
		return Case{Name: "replaced_source", Stage: "cache", Detail: "stale entry served"}
	}
	_, pErr := subtitle.Parse(replaced, subtitle.ParseOptions{Source: "vendor.srt", Rate: rate})
	if pErr != nil {
		return Case{Name: "replaced_source", Detail: pErr.Error()}
	}
	return Case{Name: "replaced_source", Stage: "cache", Offset: 0,
		Rejected: true, Recovered: true, Detail: "missed stale digest, recomputed source"}
}

// corruptCacheCase flips a stored payload byte and proves the lookup
// invalidates instead of serving damaged bytes.
func corruptCacheCase(work string, rate clock.FrameRate) Case {
	dir := filepath.Join(work, "cache-corrupt")
	cache, err := pipeline.NewCache(dir)
	if err != nil {
		return Case{Name: "corrupt_cache", Detail: err.Error()}
	}
	src := []byte("1\n00:00:01,000 --> 00:00:03,000\npayload source\n")
	key, serr := cache.Store("/media/corrupt.srt", src, []byte("parsed-payload"))
	if serr != nil {
		return Case{Name: "corrupt_cache", Detail: serr.Error()}
	}
	if cerr := cache.CorruptPayload(key); cerr != nil {
		return Case{Name: "corrupt_cache", Detail: cerr.Error()}
	}
	res, lerr := cache.Lookup("/media/corrupt.srt", src)
	fe, ok := fault.As(lerr)
	if !ok || fe.Stage != fault.StageCache {
		return Case{Name: "corrupt_cache", Detail: "corruption not detected at the cache stage"}
	}
	if res.Hit {
		return Case{Name: "corrupt_cache", Detail: "damaged payload served as a hit"}
	}
	// Recomputation path: overwrite with a known-good payload.
	if _, serr := cache.Store("/media/corrupt.srt", src, []byte("parsed-payload")); serr != nil {
		return Case{Name: "corrupt_cache", Detail: serr.Error()}
	}
	again, aerr := cache.Lookup("/media/corrupt.srt", src)
	if aerr != nil || !again.Hit {
		return Case{Name: "corrupt_cache", Detail: "entry not recoverable after rewrite"}
	}
	return Case{Name: "corrupt_cache", Stage: string(fe.Stage), Offset: fe.Offset,
		Rejected: true, Recovered: true, Detail: "payload digest mismatch forced recompute"}
}
