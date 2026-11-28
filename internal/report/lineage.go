// Package report 输出 JSONL 溯源记录：每行对应一份素材/档位的处理裁决，
// 绑定源/输出哈希、错误码、偏移、裁决依据与处理版本，保证报告与产物可对应。
package report

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"

	"bcastq/internal/media"
)

// ToolVersion 是处理版本标识，写入每条溯源记录；格式不兼容时提升。
const ToolVersion = "bcastq-1.0.0"

// Line 是一条 JSONL 溯源记录，字段名保持稳定以便下游消费。
type Line struct {
	Schema       string   `json:"schema"`
	ToolVersion  string   `json:"tool_version"`
	Case         string   `json:"case,omitempty"`
	RepName      string   `json:"rep_name,omitempty"`
	SourceHash   string   `json:"source_hash"`
	OutputHash   string   `json:"output_hash,omitempty"`
	FaultCodes   []string `json:"fault_codes,omitempty"`
	FaultCode    string   `json:"fault_code,omitempty"` // 首个故障码，便于直接过滤
	SampleOffset int64    `json:"sample_offset"`
	DamagedMS    float64  `json:"damaged_ms"`
	DriftMS      float64  `json:"manifest_drift_ms"`
	Keyframes    int      `json:"keyframes"`
	GopMaxMS     float64  `json:"gop_max_ms"`
	// 码率合规（demo clean 行）。
	TargetBPS    int64   `json:"target_bps,omitempty"`
	ActualBPS    int64   `json:"actual_bps,omitempty"`
	DeviationPct float64 `json:"deviation_pct,omitempty"`
	// 恢复信息。
	ResumedReps      []string `json:"resumed_representations,omitempty"`
	DuplicateOutputs int      `json:"duplicate_outputs"`
	LineageMatch     bool     `json:"lineage_match"`
	// 裁决依据。
	Verdict string `json:"verdict"`
}

// Journal 以 JSONL 追加写报告，并发安全；每行独立 JSON 对象。
type Journal struct {
	mu sync.Mutex
	w  io.WriteCloser
}

// NewJournal 创建/截断目标 JSONL 文件并返回 Journal，自动创建父目录。
func NewJournal(path string) (*Journal, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, media.NewFault(media.FaultIO, "mkdir report dir: %v", err)
		}
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, media.NewFault(media.FaultIO, "open report: %v", err)
	}
	return &Journal{w: f}, nil
}

// NewJournalWriter 包装任意 WriteCloser（便于测试）。
func NewJournalWriter(w io.WriteCloser) *Journal {
	return &Journal{w: w}
}

// Emit 追加一行 JSONL。
func (j *Journal) Emit(l Line) error {
	l.Schema = "bcastq.lineage/v1"
	if l.ToolVersion == "" {
		l.ToolVersion = ToolVersion
	}
	b, err := json.Marshal(l)
	if err != nil {
		return media.NewFault(media.FaultInvariant, "marshal lineage: %v", err)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, err := j.w.Write(append(b, '\n')); err != nil {
		return media.NewFault(media.FaultIO, "write lineage: %v", err)
	}
	return nil
}

// Close 关闭底层文件。
func (j *Journal) Close() error { return j.w.Close() }

// FirstFault 提取故障集首个故障的码与样本偏移；无故障返回零值。
func FirstFault(fs media.Faults) (code string, offset int64) {
	if len(fs) == 0 {
		return "", media.OffsetUnset
	}
	return fs[0].Code, fs[0].FileOffset
}
