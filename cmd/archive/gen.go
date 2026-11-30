package main

import (
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"

	"archive/internal/index"
)

// genSpec 描述样例生成参数；全部夹具本地生成，不引用外部文件。
type genSpec struct {
	dir    string
	seed   int64
	tracks int
	frames int
	faults map[string]bool
}

// genOut 记录生成结果与注入的损坏数。
type genOut struct {
	inputs      []string // 相对 dir 的输入路径
	corruptions int      // 注入的损坏总数
}

// knownFaults 为支持的故障类型。
var knownFaults = []string{"drift", "wrap", "drop", "truncated", "index-stale"}

func parseFaults(s string) (map[string]bool, error) {
	set := map[string]bool{}
	if s == "" {
		return set, nil
	}
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		ok := false
		for _, k := range knownFaults {
			if f == k {
				ok = true
			}
		}
		if !ok {
			return nil, fmt.Errorf("未知故障类型 %q（可选: %s）", f, strings.Join(knownFaults, ","))
		}
		set[f] = true
	}
	return set, nil
}

// fmtTS 将毫秒格式化为 HH:MM:SS<sep>mmm 时间戳。
func fmtTS(ms int64, sep byte) string {
	h := ms / 3600000
	ms %= 3600000
	m := ms / 60000
	ms %= 60000
	s := ms / 1000
	ms %= 1000
	return fmt.Sprintf("%02d:%02d:%02d%c%03d", h, m, s, sep, ms)
}

// generate 生成乱序、丢事件、截断字幕、回绕、漂移与过期索引样例。
func generate(spec genSpec) (genOut, error) {
	var out genOut
	rng := rand.New(rand.NewSource(spec.seed))
	if err := os.MkdirAll(filepath.Join(spec.dir, "inputs"), 0o755); err != nil {
		return out, err
	}

	nCues := spec.frames / 30 // 约每秒一条
	if nCues < 4 {
		nCues = 4
	}
	dropTrack := 2 // 偶数轨为 SRT，序号可检测空洞
	if spec.tracks <= 2 {
		dropTrack = 0
	}
	for t := 0; t < spec.tracks; t++ {
		srt := t%2 == 0
		ext := ".vtt"
		if srt {
			ext = ".srt"
		}
		name := fmt.Sprintf("inputs/track%d%s", t, ext)
		var b strings.Builder
		if !srt {
			b.WriteString("WEBVTT\n\n")
		}
		seq := 0
		for k := 0; k < nCues; k++ {
			seq++
			if spec.faults["drop"] && t == dropTrack && k%17 == 5 && k < nCues-1 {
				out.corruptions++ // 丢事件：不写该 cue，序号保留空洞
				continue          // 末尾 cue 不丢：无后续事件则空洞不可检测
			}
			start := int64(500 + k*1000 + t*100)
			end := start + 600
			if spec.faults["truncated"] && t == 0 && k%9 == 3 {
				end = start // 截断：终点不晚于起点
				out.corruptions++
			}
			text := fmt.Sprintf("track%d cue%d", t, k)
			if srt {
				fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", seq,
					fmtTS(start, ','), fmtTS(end, ','), text)
			} else {
				fmt.Fprintf(&b, "cue-%d\n%s --> %s\n%s\n\n", k,
					fmtTS(start, '.'), fmtTS(end, '.'), text)
			}
		}
		if err := os.WriteFile(filepath.Join(spec.dir, name), []byte(b.String()), 0o644); err != nil {
			return out, err
		}
		out.inputs = append(out.inputs, name)
	}

	// 时间码轨道：30000/1001 帧网格，可注入漂移与回绕。
	// 回绕模数取 1<<20 µs（约 1.05s），须大于 2 倍帧间隔以免展开歧义。
	var modulus int64
	if spec.faults["wrap"] {
		modulus = 1 << 20
		out.corruptions++
	}
	drift := spec.faults["drift"]
	if drift {
		out.corruptions++
	}
	var tc strings.Builder
	fmt.Fprintf(&tc, "# modulus=%d\n", modulus)
	for f := 0; f < spec.frames; f++ {
		exp := float64(f) * 1001.0 / 30000.0 * 1e6 // 参考时刻 µs
		act := exp
		if drift {
			act = exp*(1+50e-6) + 2000 // 50ppm 渐进漂移 + 2ms 固定偏移
		}
		act += float64(rng.Intn(6001) - 3000) // ±3ms 抖动
		raw := int64(math.Round(act))
		if modulus > 0 {
			raw = ((raw % modulus) + modulus) % modulus
		}
		fmt.Fprintf(&tc, "%d %d\n", f, raw)
	}
	tcName := "inputs/timecode.tc"
	if err := os.WriteFile(filepath.Join(spec.dir, tcName), []byte(tc.String()), 0o644); err != nil {
		return out, err
	}
	out.inputs = append(out.inputs, tcName)

	// 过期索引：摘要与当前输入不一致，应被拒绝并重建。
	if spec.faults["index-stale"] {
		out.corruptions++
		stale := &index.Index{Version: index.IndexVersion}
		for _, n := range out.inputs {
			stale.Files = append(stale.Files, index.FileEntry{
				Path: n, Kind: index.KindOf(n), Size: 1, Digest: "stale-digest",
			})
		}
		if err := stale.Save(filepath.Join(spec.dir, "index.json")); err != nil {
			return out, err
		}
	}
	return out, nil
}
