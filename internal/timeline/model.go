// Package timeline 定义统一时间基准、多轨时间线模型与可定位误差类型。
package timeline

import "fmt"

// 时间基准边界。
const (
	// MinSampleRate / MaxSampleRate 限定单轨采样率（Hz）。
	MinSampleRate = 8000
	MaxSampleRate = 192000
	// MaxTracks 限定时间线轨道数。
	MaxTracks = 32
	// WrapMod 为媒体时钟回绕周期（2^33，90kHz 时钟约 26.5 小时）。
	WrapMod int64 = 1 << 33
)

// 错误分类码：决定进程退出码（InvalidInput=2，Internal=1）。
const (
	CodeInvalidInput = "invalid_input" // 可预期的损坏/越界输入
	CodeInternal     = "internal"      // 不应发生的内部不变量破坏
)

// Error 携带错误分类码与可定位节点（轨道/剪辑/包）。
type Error struct {
	Code     string
	Track    string
	Node     string
	Message  string
	Internal bool
}

func (e *Error) Error() string {
	loc := e.Track
	if e.Node != "" {
		if loc != "" {
			loc += "/"
		}
		loc += e.Node
	}
	if loc == "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("%s at %s: %s", e.Code, loc, e.Message)
}

// NewInputError 构造输入拒绝类错误（退出码 2）。
func NewInputError(track, node, format string, args ...any) error {
	return &Error{Code: CodeInvalidInput, Track: track, Node: node, Message: fmt.Sprintf(format, args...)}
}

// NewInternalError 构造内部错误（退出码 1）。
func NewInternalError(track, node, format string, args ...any) error {
	return &Error{Code: CodeInternal, Track: track, Node: node, Message: fmt.Sprintf(format, args...), Internal: true}
}

// IsInternal 报告 err 是否为内部错误。
func IsInternal(err error) bool {
	if e, ok := err.(*Error); ok {
		return e.Internal
	}
	return false
}

// TimeBase 是统一媒体时间基准：所有时间戳以 ticks 表示，rate 为每秒 tick 数。
type TimeBase struct {
	Rate int64 `json:"rate"`
}

// Seconds 把 ticks 换算为秒。
func (t TimeBase) Seconds(ticks int64) float64 {
	if t.Rate <= 0 {
		return 0
	}
	return float64(ticks) / float64(t.Rate)
}

// ColorMeta 描述色彩元数据；零值字段表示缺失，需从上游继承。
type ColorMeta struct {
	// Range: "limited" | "full"，空串表示缺失。
	Range string `json:"range,omitempty"`
	// Primaries: 如 "bt709" / "bt2020"，空串表示缺失。
	Primaries string `json:"primaries,omitempty"`
	// Transfer: 如 "sdr" / "hlg" / "pq"，空串表示缺失。
	Transfer string `json:"transfer,omitempty"`
}

// Empty 报告色彩元数据是否全部缺失。
func (c ColorMeta) Empty() bool {
	return c.Range == "" && c.Primaries == "" && c.Transfer == ""
}

// Clip 是轨道上的一个剪辑点（半开区间 [Start, End)）。
type Clip struct {
	ID     string `json:"id"`
	Start  int64  `json:"start"`
	End    int64  `json:"end"`
	Source string `json:"source"`
	// Keyframes 为源侧关键帧偏移（相对 Start），用于随机访问索引。
	Keyframes []int64 `json:"keyframes,omitempty"`
	// Color 为本剪辑声明的色彩元数据，字段可缺失。
	Color ColorMeta `json:"color,omitempty"`
}

// Transition 是两个剪辑之间的转场片段（半开区间 [Start, End)）。
type Transition struct {
	ID       string `json:"id"`
	FromClip string `json:"from_clip"`
	ToClip   string `json:"to_clip"`
	Start    int64  `json:"start"`
	End      int64  `json:"end"`
}

// TrackKind 区分视频轨与音频轨。
type TrackKind string

// 支持的轨道种类。
const (
	KindVideo TrackKind = "video"
	KindAudio TrackKind = "audio"
)

// Track 是时间线中的一条轨道；轨道顺序由切片位置保留。
type Track struct {
	ID          string       `json:"id"`
	Kind        TrackKind    `json:"kind"`
	Priority    int          `json:"priority"`
	SampleRate  int          `json:"sample_rate,omitempty"`
	Layout      string       `json:"layout,omitempty"` // mono/stereo/5.1/...
	Clips       []Clip       `json:"clips"`
	Transitions []Transition `json:"transitions,omitempty"`
	// DependsOn 声明轨道间依赖（上游轨道 ID），驱动图排序与色彩继承。
	DependsOn []string `json:"depends_on,omitempty"`
}

// Timeline 是解析后的多轨时间线（统一时间基准）。
type Timeline struct {
	TimeBase TimeBase `json:"time_base"`
	Tracks   []Track  `json:"tracks"`
}

// Track 按 ID 查找轨道，未找到返回 nil。
func (tl *Timeline) Track(id string) *Track {
	for i := range tl.Tracks {
		if tl.Tracks[i].ID == id {
			return &tl.Tracks[i]
		}
	}
	return nil
}
