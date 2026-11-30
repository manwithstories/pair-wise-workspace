// Package pipeline 编排时间线恢复与提交，支持阶段检查点与中断恢复。
package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"

	"medialine/internal/audio"
	"medialine/internal/graph"
	"medialine/internal/index"
	"medialine/internal/segment"
	"medialine/internal/timeline"
	"medialine/internal/video"
)

// 阶段名，按执行顺序排列；检查点以完成的最后阶段为准。
const (
	StageParse     = "parse"
	StageOrder     = "order"
	StageNormalize = "normalize"
	StageRepair    = "repair"
	StageColor     = "color"
	StageIndex     = "index"
	StageHash      = "hash"
)

// ErrInterrupted 表示流水线在指定阶段后被注入中断（用于检查点恢复演示）。
var ErrInterrupted = timeline.NewInternalError("", "", "pipeline interrupted after stage")

// stages 为完整阶段序列。
var stages = []string{StageParse, StageOrder, StageNormalize, StageRepair, StageColor, StageIndex, StageHash}

// StageNames 返回完整阶段序列，用于演示与校验。
func StageNames() []string {
	out := make([]string, len(stages))
	copy(out, stages)
	return out
}

// PacketMap 按轨道 ID 提供待修复的原始媒体包。
type PacketMap map[string][]timeline.Packet

// Config 是一次流水线运行的配置。
type Config struct {
	Timeline    *timeline.Timeline
	Packets     PacketMap
	AudioTarget audio.Target
	// CheckpointDir 为检查点目录；为空则不做持久化检查点。
	CheckpointDir string
	// FailAfter 非空时在该阶段成功后注入中断（模拟值守中断）。
	FailAfter string
}

// Result 是流水线产物。
type Result struct {
	Order     []graph.Node
	Audio     []audio.NormalizedTrack
	Repair    map[string]timeline.RepairStats
	Colors    map[string]video.ResolvedColor
	Index     *index.Index
	Hashes    []segment.Hash
	Recovered bool // 本次运行是否从检查点恢复
}

// Run 执行完整流水线；中断后再次调用会从最后完整阶段恢复。
func Run(cfg Config) (*Result, error) {
	if cfg.Timeline == nil {
		return nil, timeline.NewInternalError("", "", "流水线缺少时间线输入")
	}
	res := &Result{Repair: map[string]timeline.RepairStats{}}
	done, err := loadCheckpoint(cfg.CheckpointDir)
	if err != nil {
		return nil, err
	}
	res.Recovered = len(done.Completed) > 0

	skip := func(stage string) bool { return done.Completed[stage] }

	if !skip(StageParse) {
		if _, err := timeline.Roundtrip(cfg.Timeline); err != nil {
			return nil, err
		}
		if err := mark(cfg, done, StageParse); err != nil {
			return nil, err
		}
	}
	if !skip(StageOrder) {
		order, err := graph.Order(cfg.Timeline)
		if err != nil {
			return nil, err
		}
		res.Order = order
		if err := mark(cfg, done, StageOrder); err != nil {
			return nil, err
		}
	} else {
		res.Order, _ = graph.Order(cfg.Timeline)
	}

	if !skip(StageNormalize) {
		var norms []audio.NormalizedTrack
		for i := range cfg.Timeline.Tracks {
			tr := &cfg.Timeline.Tracks[i]
			if tr.Kind != timeline.KindAudio {
				continue
			}
			n, err := audio.NormalizeTrack(tr, cfg.AudioTarget)
			if err != nil {
				return nil, err
			}
			norms = append(norms, n)
		}
		res.Audio = norms
		if err := mark(cfg, done, StageNormalize); err != nil {
			return nil, err
		}
	}

	if !skip(StageRepair) {
		stats := map[string]timeline.RepairStats{}
		for i := range cfg.Timeline.Tracks {
			tr := &cfg.Timeline.Tracks[i]
			pkts := cfg.Packets[tr.ID]
			if len(pkts) == 0 {
				continue
			}
			// 容差取 90kHz 下 2 个 tick。
			_, st, err := timeline.RepairPackets(tr.ID, pkts, 2)
			if err != nil {
				return nil, err
			}
			stats[tr.ID] = st
		}
		res.Repair = stats
		if err := mark(cfg, done, StageRepair); err != nil {
			return nil, err
		}
	}

	if !skip(StageColor) {
		colors, err := video.ResolveColors(cfg.Timeline, res.Order)
		if err != nil {
			return nil, err
		}
		res.Colors = colors
		if err := mark(cfg, done, StageColor); err != nil {
			return nil, err
		}
	}

	if !skip(StageIndex) {
		idx, err := index.Build(cfg.Timeline)
		if err != nil {
			return nil, err
		}
		res.Index = idx
		if err := mark(cfg, done, StageIndex); err != nil {
			return nil, err
		}
	} else {
		res.Index, _ = index.Build(cfg.Timeline)
	}

	if !skip(StageHash) {
		var hashes []segment.Hash
		for i := range cfg.Timeline.Tracks {
			tr := &cfg.Timeline.Tracks[i]
			for _, seg := range segmentsOfTrack(tr) {
				h, err := segment.HashSegment(seg)
				if err != nil {
					return nil, err
				}
				hashes = append(hashes, h)
			}
		}
		res.Hashes = hashes
		if err := mark(cfg, done, StageHash); err != nil {
			return nil, err
		}
	} else {
		res.Hashes, _ = recomputeHashes(cfg.Timeline)
	}
	return res, nil
}

// ExportSegments 返回一条轨道上全部待哈希片段，供 CLI 与外部独立核验复用。
func ExportSegments(tr *timeline.Track) []segment.Segment {
	return segmentsOfTrack(tr)
}

// segmentsOfTrack 从轨道剪辑与转场生成待哈希片段。
// 载荷含确定性边界头；视频片段额外附加 imaging 离屏帧的感知指纹。
func segmentsOfTrack(tr *timeline.Track) []segment.Segment {
	var segs []segment.Segment
	framePayload := func(clipID string) [][]byte {
		if tr.Kind != timeline.KindVideo {
			return nil
		}
		return [][]byte{video.RenderOffscreenFrame(tr.ID, clipID).Fingerprint()}
	}
	for ci := range tr.Clips {
		c := &tr.Clips[ci]
		segs = append(segs, segment.Segment{
			TrackID: tr.ID, ClipID: c.ID, Start: c.Start, End: c.End, Source: c.Source,
			Kind:     segment.KindClip,
			Payloads: append(payloadFor(tr.ID, c.ID, c.Start, c.End), framePayload(c.ID)...),
		})
	}
	for xi := range tr.Transitions {
		x := &tr.Transitions[xi]
		segs = append(segs, segment.Segment{
			TrackID: tr.ID, ClipID: x.ID, Start: x.Start, End: x.End,
			Source: tr.Clips[0].Source, Kind: segment.KindTransition,
			Payloads: append(payloadFor(tr.ID, x.ID, x.Start, x.End), framePayload(x.ID)...),
		})
	}
	return segs
}

func recomputeHashes(tl *timeline.Timeline) ([]segment.Hash, error) {
	var hashes []segment.Hash
	for i := range tl.Tracks {
		for _, seg := range segmentsOfTrack(&tl.Tracks[i]) {
			h, err := segment.HashSegment(seg)
			if err != nil {
				return nil, err
			}
			hashes = append(hashes, h)
		}
	}
	return hashes, nil
}

// payloadFor 依据片段身份与边界派生确定性载荷（纯本地，无外部输入）。
func payloadFor(track, clip string, start, end int64) [][]byte {
	key := []byte(track + "|" + clip)
	head := make([]byte, 0, len(key)+16)
	head = append(head, key...)
	head = append(head,
		byte(start>>56), byte(start>>48), byte(start>>40), byte(start>>32),
		byte(start>>24), byte(start>>16), byte(start>>8), byte(start),
		byte(end>>56), byte(end>>48), byte(end>>40), byte(end>>32),
		byte(end>>24), byte(end>>16), byte(end>>8), byte(end))
	return [][]byte{head}
}

// checkpoint 持久化已完成阶段。
type checkpoint struct {
	Completed map[string]bool `json:"completed"`
}

func checkpointPath(dir string) string {
	return filepath.Join(dir, "checkpoint.json")
}

func loadCheckpoint(dir string) (checkpoint, error) {
	cp := checkpoint{Completed: map[string]bool{}}
	if dir == "" {
		return cp, nil
	}
	data, err := os.ReadFile(checkpointPath(dir))
	if os.IsNotExist(err) {
		return cp, nil
	}
	if err != nil {
		return cp, timeline.NewInternalError("", "", "读取检查点失败: %v", err)
	}
	if err := json.Unmarshal(data, &cp); err != nil {
		return cp, timeline.NewInputError("", "", "检查点损坏: %v", err)
	}
	if cp.Completed == nil {
		cp.Completed = map[string]bool{}
	}
	return cp, nil
}

func mark(cfg Config, cp checkpoint, stage string) error {
	cp.Completed[stage] = true
	if cfg.FailAfter == stage {
		// 中断：仍持久化已完整完成的阶段，但不继续后续阶段。
		if cfg.CheckpointDir != "" {
			if err := persist(cfg.CheckpointDir, cp); err != nil {
				return err
			}
		}
		return ErrInterrupted
	}
	if cfg.CheckpointDir == "" {
		return nil
	}
	return persist(cfg.CheckpointDir, cp)
}

func persist(dir string, cp checkpoint) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return timeline.NewInternalError("", "", "创建检查点目录失败: %v", err)
	}
	data, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return timeline.NewInternalError("", "", "序列化检查点失败: %v", err)
	}
	if err := os.WriteFile(checkpointPath(dir), data, 0o644); err != nil {
		return timeline.NewInternalError("", "", "写入检查点失败: %v", err)
	}
	return nil
}
