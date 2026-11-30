package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"archive/internal/clock"
	"archive/internal/index"
	"archive/internal/metrics"
	"archive/internal/render"
	"archive/internal/stream"
	"archive/internal/subtitle"
	"archive/internal/timeline"
)

// pipeConfig 流水线参数。
type pipeConfig struct {
	dir         string
	seed        int64
	tracks      int
	frames      int
	faults      map[string]bool
	resume      bool
	writeFrames bool
}

// pipeResult 流水线结果。
type pipeResult struct {
	report       metrics.Report
	manifestHash string
	issues       []timeline.Issue
}

var outFrameRate = clock.FPS2997 // 输出制式 30000/1001（丢帧）

type tcSample struct {
	frame int64
	raw   int64
}

// parseTimecode 解析时间码文件："# modulus=N" 头 + "帧号 原始时间戳(µs)" 行。
func parseTimecode(data []byte) ([]tcSample, int64, error) {
	var samples []tcSample
	var modulus int64
	for ln, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if _, err := fmt.Sscanf(line, "# modulus=%d", &modulus); err != nil {
				return nil, 0, fmt.Errorf("时间码头损坏 行%d", ln+1)
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, 0, fmt.Errorf("时间码行损坏 行%d", ln+1)
		}
		f, err1 := strconv.ParseInt(fields[0], 10, 64)
		raw, err2 := strconv.ParseInt(fields[1], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, 0, fmt.Errorf("时间码行损坏 行%d", ln+1)
		}
		samples = append(samples, tcSample{frame: f, raw: raw})
	}
	return samples, modulus, nil
}

func trackName(p string) string {
	base := filepath.Base(p)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// runPipeline 执行完整恢复流水线：生成样例→索引→解析→时基恢复→
// 合轨→流式渲染→统计，全部确定性可复核。
func runPipeline(cfg pipeConfig) (pipeResult, error) {
	var res pipeResult
	gen, err := generate(genSpec{dir: cfg.dir, seed: cfg.seed,
		tracks: cfg.tracks, frames: cfg.frames, faults: cfg.faults})
	if err != nil {
		return res, err
	}

	// 1. 索引：摘要变化即拒绝旧索引并重建。
	idxPath := filepath.Join(cfg.dir, "index.json")
	var idx *index.Index
	rebuilt := false
	if loaded, lerr := index.Load(idxPath); lerr == nil {
		if stale, reasons := loaded.Stale(cfg.dir); stale {
			rebuilt = true
			res.issues = append(res.issues, timeline.Issue{
				Kind: timeline.KindStaleIndex, Recovered: true,
				Pos: timeline.SourcePos{File: "index.json", Frame: -1},
				Msg: "索引过期已重建: " + strings.Join(reasons, "; "),
			})
		} else {
			idx = loaded
		}
	}
	if idx == nil {
		if idx, err = index.Scan(cfg.dir, gen.inputs); err != nil {
			return res, err
		}
		if err = idx.Save(idxPath); err != nil {
			return res, err
		}
	}

	// 2. 解析字幕与时间码轨道。
	tracks := map[string][]timeline.Event{}
	var expect []string
	var tcData []byte
	for _, fe := range idx.Files {
		data, rerr := os.ReadFile(filepath.Join(cfg.dir, fe.Path))
		if rerr != nil {
			return res, rerr
		}
		name := trackName(fe.Path)
		switch fe.Kind {
		case "srt", "vtt":
			parse := subtitle.ParseSRT
			if fe.Kind == "vtt" {
				parse = subtitle.ParseVTT
			}
			evs, iss, perr := parse(data, fe.Path, name)
			if perr != nil {
				return res, perr
			}
			tracks[name] = evs
			expect = append(expect, name)
			res.issues = append(res.issues, iss...)
		case "timecode":
			tcData = data
		}
	}

	// 3. 时基恢复：回绕展开 + 漂移校正，异常跳变只标记不改写。
	samples, modulus, err := parseTimecode(tcData)
	if err != nil {
		return res, err
	}
	uw := &clock.Unwrapper{Modulus: modulus, MaxJump: 500_000}
	var dc clock.DriftCorrector
	unwrapped := make([]int64, len(samples))
	for i, s := range samples {
		v, ok := uw.Unwrap(s.raw)
		if !ok {
			res.issues = append(res.issues, timeline.Issue{
				Kind: timeline.KindUnwrapJump, Recovered: false,
				Pos: timeline.SourcePos{File: "timecode", Frame: s.frame},
				Msg: "异常跳变，标记不可信区间",
			})
		}
		unwrapped[i] = v
		exp := outFrameRate.FrameToTime(s.frame).Float64()
		dc.Add(exp, float64(v)/1e6)
	}
	if modulus > 0 {
		res.issues = append(res.issues, timeline.Issue{
			Kind: timeline.KindWrap, Recovered: true,
			Pos: timeline.SourcePos{File: "timecode", Frame: -1},
			Msg: fmt.Sprintf("时间戳回绕已展开 modulus=%d", modulus),
		})
	}
	if slope, _, ok := dc.Params(); ok && math.Abs(slope) > 2e-5 {
		res.issues = append(res.issues, timeline.Issue{
			Kind: timeline.KindDrift, Recovered: true,
			Pos: timeline.SourcePos{File: "timecode", Frame: -1},
			Msg: fmt.Sprintf("时钟漂移已校正 slope=%.3g s/s", slope),
		})
	}
	syncErrs := make([]float64, len(samples))
	for i, s := range samples {
		exp := outFrameRate.FrameToTime(s.frame).Float64()
		_, residual := dc.Correct(exp, float64(unwrapped[i])/1e6)
		syncErrs[i] = residual * 1000
	}

	// 4. 合轨：同一时基，损坏记录带源位置。
	events, mIssues := timeline.Merge(tracks, expect)
	res.issues = append(res.issues, mIssues...)

	// 5. 流式渲染：背压限内存，检查点续跑，帧哈希确定。
	frameHashes := make([]string, cfg.frames)
	framesDir := filepath.Join(cfg.dir, "frames")
	if cfg.writeFrames {
		if err := os.MkdirAll(framesDir, 0o755); err != nil {
			return res, err
		}
	}
	handler := func(write bool) stream.Handler {
		return func(f int64) (string, error) {
			t := outFrameRate.FrameToTime(f)
			var active []string
			for _, ev := range events {
				if ev.Start.Cmp(t) <= 0 && t.Cmp(ev.End) < 0 {
					active = append(active, ev.Track+":"+ev.Text)
				}
			}
			img := render.Render(render.Spec{
				Width: 160, Height: 90, Number: f,
				Timecode: outFrameRate.FormatTimecode(f), Active: active,
			})
			data, sum, err := render.EncodePNG(img)
			if err != nil {
				return "", err
			}
			if write {
				p := filepath.Join(framesDir, fmt.Sprintf("%06d.png", f))
				if err := os.WriteFile(p, data, 0o644); err != nil {
					return "", err
				}
			}
			frameHashes[f] = sum
			return sum, nil
		}
	}

	cpPath := filepath.Join(cfg.dir, "checkpoint.json")
	opts := stream.Options{
		TotalFrames: int64(cfg.frames), Chunk: 8,
		CheckpointEvery: 100, CheckpointPath: cpPath,
	}
	var lat []float64
	var finalHash string
	failures := 0
	interruptAt := int64(cfg.frames) * 3 / 5
	switch {
	case cfg.resume && interruptAt > 0:
		opts.InterruptAt = interruptAt
		r1, err1 := stream.Run(opts, handler(cfg.writeFrames))
		lat = append(lat, r1.LatencyMs...)
		failures += r1.Failures
		if !errors.Is(err1, stream.ErrInterrupt) {
			return res, fmt.Errorf("预期中断未发生: %w", err1)
		}
		opts.InterruptAt = 0
		opts.Resume = true
		r2, err2 := stream.Run(opts, handler(cfg.writeFrames))
		if err2 != nil {
			return res, err2
		}
		lat = append(lat, r2.LatencyMs...)
		failures += r2.Failures
		finalHash = r2.FinalHash
	default:
		r, err1 := stream.Run(opts, handler(cfg.writeFrames))
		if err1 != nil {
			return res, err1
		}
		lat = r.LatencyMs
		failures = r.Failures
		finalHash = r.FinalHash
	}

	// 参考执行（不落盘），核验续跑产物哈希一致。
	ref, err := stream.Run(stream.Options{
		TotalFrames: int64(cfg.frames), Chunk: 8,
	}, handler(false))
	if err != nil {
		return res, err
	}
	resumeHashEqual := finalHash == ref.FinalHash

	for f, h := range frameHashes {
		if h == "" {
			return res, fmt.Errorf("帧 %d 缺失", f)
		}
	}

	// 6. 帧序列清单：帧号、时间码、SHA-256。
	var mb strings.Builder
	for f, h := range frameHashes {
		fmt.Fprintf(&mb, "%06d %s %s\n", f, outFrameRate.FormatTimecode(int64(f)), h)
	}
	res.manifestHash = index.DigestBytes([]byte(mb.String()))
	if cfg.writeFrames {
		if err := os.WriteFile(filepath.Join(cfg.dir, "manifest.txt"),
			[]byte(mb.String()), 0o644); err != nil {
			return res, err
		}
	}

	recovered, _ := timeline.CountRecovered(res.issues)
	rate := 1.0
	if gen.corruptions > 0 {
		rate = float64(recovered) / float64(gen.corruptions)
	}
	res.report = metrics.Report{
		Frames:               int64(cfg.frames),
		SyncErrorMs:          metrics.MaxAbs(syncErrs),
		PacketRecoveryRate:   rate,
		P95LatencyMs:         metrics.Percentile(lat, 95),
		CorruptionsTotal:     gen.corruptions,
		CorruptionsRecovered: recovered,
		Failures:             failures,
		IndexRebuilt:         rebuilt,
		ResumeHashEqual:      resumeHashEqual,
	}
	return res, nil
}
