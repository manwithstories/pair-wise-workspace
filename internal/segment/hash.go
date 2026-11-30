// Package segment 计算并独立核验片段哈希，证明流水线产物与源数据一致。
package segment

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strconv"
	"strings"

	"medialine/internal/timeline"
)

// Segment 是参与哈希的一个时间线片段（剪辑或转场）。
type Segment struct {
	TrackID  string
	ClipID   string
	Start    int64
	End      int64
	Source   string
	Kind     string // "clip" | "transition"
	Payloads [][]byte
}

// 片段类型。
const (
	KindClip       = "clip"
	KindTransition = "transition"
)

// Hash 是片段的 SHA-256 摘要（十六进制）。
type Hash struct {
	TrackID string
	ClipID  string
	SHA256  string
}

// unsafePathPrefixes 为禁止出现在来源标识中的路径越界模式。
var unsafePathPrefixes = []string{"..", "/", "\\"}

// validateSource 拒绝路径越界与空来源，防止哈希绑定到工作区外文件。
func validateSource(source string) error {
	if source == "" {
		return timeline.NewInputError("", "", "片段缺少来源标识")
	}
	for _, p := range unsafePathPrefixes {
		if strings.Contains(source, p) {
			return timeline.NewInputError("", "", "来源标识含路径越界模式 %q: %q", p, source)
		}
	}
	return nil
}

// HashSegment 对单个片段做确定性 SHA-256：先写入规范化头部，再顺序写入载荷。
func HashSegment(seg Segment) (Hash, error) {
	if seg.TrackID == "" || seg.ClipID == "" {
		return Hash{}, timeline.NewInputError(seg.TrackID, seg.ClipID, "片段缺少轨道或剪辑标识")
	}
	if seg.End <= seg.Start {
		return Hash{}, timeline.NewInputError(seg.TrackID, seg.ClipID, "片段边界非法 [%d,%d)", seg.Start, seg.End)
	}
	if err := validateSource(seg.Source); err != nil {
		return Hash{}, timeline.NewInputError(seg.TrackID, seg.ClipID, "%v", err)
	}
	h := sha256.New()
	writeHeader(h, seg)
	for _, p := range seg.Payloads {
		// 长度前缀防止相邻载荷拼接产生歧义。
		writeLen(h, len(p))
		h.Write(p)
	}
	return Hash{
		TrackID: seg.TrackID,
		ClipID:  seg.ClipID,
		SHA256:  hex.EncodeToString(h.Sum(nil)),
	}, nil
}

func writeHeader(w io.Writer, seg Segment) {
	io.WriteString(w, "medialine/segment/v1\n")
	io.WriteString(w, "kind=")
	io.WriteString(w, seg.Kind)
	io.WriteString(w, "\ntrack=")
	io.WriteString(w, seg.TrackID)
	io.WriteString(w, "\nclip=")
	io.WriteString(w, seg.ClipID)
	io.WriteString(w, "\nsource=")
	io.WriteString(w, seg.Source)
	io.WriteString(w, "\nstart=")
	io.WriteString(w, formatInt(seg.Start))
	io.WriteString(w, "\nend=")
	io.WriteString(w, formatInt(seg.End))
	io.WriteString(w, "\n")
}

func writeLen(w io.Writer, n int) {
	io.WriteString(w, "len=")
	io.WriteString(w, formatInt(int64(n)))
	io.WriteString(w, "\n")
}

func formatInt(v int64) string {
	return strconv.FormatInt(v, 10)
}

// VerifySet 重新计算一组片段的哈希并与期望值逐片段比对。
// 返回匹配数；不匹配的片段 ID 收集到 mismatch。
func VerifySet(segs []Segment, want []Hash) (matched int, mismatch []string, err error) {
	got := make(map[string]Hash, len(segs))
	for _, seg := range segs {
		h, err := HashSegment(seg)
		if err != nil {
			return 0, nil, err
		}
		got[h.TrackID+"/"+h.ClipID] = h
	}
	for _, w := range want {
		g, ok := got[w.TrackID+"/"+w.ClipID]
		if !ok || g.SHA256 != w.SHA256 {
			mismatch = append(mismatch, w.TrackID+"/"+w.ClipID)
			continue
		}
		matched++
	}
	return matched, mismatch, nil
}
