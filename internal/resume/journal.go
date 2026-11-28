// Package resume 管理检查点：记录源/配置哈希、已提交样本范围与产物哈希，
// 只在临时输出校验通过后原子提交，重跑复用可信结果。
package resume

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"bcastq/internal/media"
)

// JournalVersion 是检查点格式版本，结构不兼容时必须提升。
const JournalVersion = 1

// Range 是已提交的闭开样本区间 [Start, End)。
type Range struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// Checkpoint 是单表示层的可恢复状态。
type Checkpoint struct {
	Version       int      `json:"version"`
	RepName       string   `json:"rep_name"`
	SourceHash    string   `json:"source_hash"`
	ConfigHash    string   `json:"config_hash"`
	Committed     []Range  `json:"committed_ranges"`
	OutputHash    string   `json:"output_hash"`
	OutputPath    string   `json:"output_path"`
	Complete      bool     `json:"complete"`
}

// Journal 以一个 JSON 文件持久化全部档位的检查点。
type Journal struct {
	dir  string
	path string
}

// New 在 dir 下打开（或准备创建）检查点 journal.json。
func New(dir string) *Journal {
	return &Journal{dir: dir, path: filepath.Join(dir, "journal.json")}
}

// HashBytes 返回数据的 SHA-256 十六进制摘要。
func HashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ConfigHash 对规范化后的配置 JSON 求哈希，保证参数变化可被检出。
func ConfigHash(cfg any) (string, error) {
	b, err := json.Marshal(cfg)
	if err != nil {
		return "", media.NewFault(media.FaultInvariant, "marshal config: %v", err)
	}
	return HashBytes(b), nil
}

// Load 读取并校验检查点；文件不存在返回 (nil, nil)，损坏返回结构化故障。
func (j *Journal) Load() (map[string]*Checkpoint, error) {
	b, err := os.ReadFile(j.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]*Checkpoint{}, nil
	}
	if err != nil {
		return nil, media.NewFault(media.FaultIO, "read journal: %v", err)
	}
	var cps map[string]*Checkpoint
	if err := json.Unmarshal(b, &cps); err != nil {
		return nil, media.NewFault(media.FaultCheckpointCorrupt, "parse journal: %v", err)
	}
	for name, cp := range cps {
		if cp.Version != JournalVersion {
			return nil, media.NewFault(media.FaultCheckpointCorrupt,
				"rep %s journal version %d != %d", name, cp.Version, JournalVersion)
		}
	}
	return cps, nil
}

// Reusable 判断已有检查点是否可复用：源与配置哈希必须完全一致且已完成。
func Reusable(cp *Checkpoint, sourceHash, configHash string) bool {
	if cp == nil || !cp.Complete {
		return false
	}
	return cp.SourceHash == sourceHash && cp.ConfigHash == configHash
}

// Guard 拒绝在源或参数变化时沿用旧检查点，返回 CHECKPOINT_MISMATCH。
func Guard(cp *Checkpoint, sourceHash, configHash string) *media.Fault {
	if cp == nil {
		return nil
	}
	if cp.SourceHash != sourceHash {
		return media.NewFault(media.FaultCheckpointMismatch,
			"source changed: journal=%s actual=%s", cp.SourceHash, sourceHash)
	}
	if cp.ConfigHash != configHash {
		return media.NewFault(media.FaultCheckpointMismatch,
			"config changed: journal=%s actual=%s", cp.ConfigHash, configHash)
	}
	return nil
}

// Commit 在临时输出校验通过后，把检查点与产物原子落盘。
// tmpOutput 会被重命名为最终路径；任一前置校验失败都不会留下部分产物。
func (j *Journal) Commit(cp *Checkpoint, tmpOutput string, verify func(path string) error) error {
	if err := os.MkdirAll(j.dir, 0o755); err != nil {
		return media.NewFault(media.FaultIO, "mkdir journal dir: %v", err)
	}
	// 1) 校验临时输出。
	if err := verify(tmpOutput); err != nil {
		return media.NewFault(media.FaultOutputVerify, "tmp output verify: %v", err)
	}
	// 2) 原子重命名为最终产物。
	if err := os.MkdirAll(filepath.Dir(cp.OutputPath), 0o755); err != nil {
		return media.NewFault(media.FaultIO, "mkdir output dir: %v", err)
	}
	if err := os.Rename(tmpOutput, cp.OutputPath); err != nil {
		return media.NewFault(media.FaultIO, "rename output: %v", err)
	}
	// 3) 加载现有 journal，合并本档位后原子写回（临时文件 + rename）。
	cps, err := j.Load()
	if err != nil {
		return err
	}
	cps[cp.RepName] = cp
	return j.writeAtomic(cps)
}

// writeAtomic 用“同目录临时文件 + rename”保证 journal 原子可见。
func (j *Journal) writeAtomic(cps map[string]*Checkpoint) error {
	b, err := json.MarshalIndent(cps, "", "  ")
	if err != nil {
		return media.NewFault(media.FaultCheckpointCorrupt, "marshal journal: %v", err)
	}
	tmp := filepath.Join(j.dir, fmt.Sprintf(".journal-%d.tmp", os.Getpid()))
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return media.NewFault(media.FaultIO, "write journal tmp: %v", err)
	}
	if err := os.Rename(tmp, j.path); err != nil {
		return media.NewFault(media.FaultIO, "rename journal: %v", err)
	}
	return nil
}
