package index

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// MaxFileSize 单文件上限，拒绝超限输入。
const MaxFileSize = 64 << 20 // 64MiB

// IndexVersion 索引格式版本。
const IndexVersion = 1

// FileEntry 记录一个输入文件的摘要与类别。
type FileEntry struct {
	Path   string `json:"path"`   // 相对 root 的路径
	Kind   string `json:"kind"`   // srt / vtt / timecode
	Size   int64  `json:"size"`
	Digest string `json:"digest"` // SHA-256 十六进制
}

// Index 为可复核的输入索引。
type Index struct {
	Version int         `json:"version"`
	Files   []FileEntry `json:"files"`
}

// ValidatePath 拒绝绝对路径与路径逃逸。
func ValidatePath(name string) error {
	if name == "" {
		return fmt.Errorf("index: 空路径")
	}
	if filepath.IsAbs(name) || strings.HasPrefix(name, "/") {
		return fmt.Errorf("index: 拒绝绝对路径 %q", name)
	}
	clean := path.Clean(name)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("index: 拒绝路径逃逸 %q", name)
	}
	return nil
}

// KindOf 按扩展名判定输入类别。
func KindOf(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".srt":
		return "srt"
	case ".vtt":
		return "vtt"
	case ".tc", ".timecode":
		return "timecode"
	}
	return "unknown"
}

// Scan 计算各输入文件摘要并生成索引；names 为相对 root 的路径。
func Scan(root string, names []string) (*Index, error) {
	idx := &Index{Version: IndexVersion}
	for _, name := range names {
		if err := ValidatePath(name); err != nil {
			return nil, err
		}
		full := filepath.Join(root, name)
		st, err := os.Stat(full)
		if err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		if st.Size() > MaxFileSize {
			return nil, fmt.Errorf("index: 文件超限 %s (%d)", name, st.Size())
		}
		d, err := DigestFile(full)
		if err != nil {
			return nil, err
		}
		idx.Files = append(idx.Files, FileEntry{
			Path: name, Kind: KindOf(name), Size: st.Size(), Digest: d,
		})
	}
	return idx, nil
}

// Save 将索引写入 path（JSON，便于人工复核）。
func (i *Index) Save(p string) error {
	data, err := json.MarshalIndent(i, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, append(data, '\n'), 0o644)
}

// Load 读取索引文件。
func Load(p string) (*Index, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var idx Index
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, fmt.Errorf("index: 索引损坏: %w", err)
	}
	if idx.Version != IndexVersion {
		return nil, fmt.Errorf("index: 版本不兼容 %d", idx.Version)
	}
	return &idx, nil
}

// Stale 对比当前输入摘要，返回是否过期及原因列表；
// 文件缺失、大小或摘要不一致均视为过期。
func (i *Index) Stale(root string) (bool, []string) {
	var reasons []string
	for _, fe := range i.Files {
		full := filepath.Join(root, fe.Path)
		st, err := os.Stat(full)
		if err != nil {
			reasons = append(reasons, fe.Path+": 文件缺失")
			continue
		}
		if st.Size() != fe.Size {
			reasons = append(reasons, fe.Path+": 大小变化")
			continue
		}
		d, err := DigestFile(full)
		if err != nil {
			reasons = append(reasons, fe.Path+": "+err.Error())
			continue
		}
		if d != fe.Digest {
			reasons = append(reasons, fe.Path+": 摘要不一致")
		}
	}
	return len(reasons) > 0, reasons
}
