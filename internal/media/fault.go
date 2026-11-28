package media

import "fmt"

// 稳定错误码：跨重跑与版本保持不变，报告与 JSONL 直接引用这些字符串。
const (
	FaultBoxTruncated       = "BOX_TRUNCATED"         // 盒声明越界或文件在盒结束前截断
	FaultBoxDepthExceeded   = "BOX_DEPTH_EXCEEDED"    // 嵌套深度超过上限
	FaultSampleCountOOB     = "SAMPLE_COUNT_OOB"      // 样本表条目数超过上限或与样本总量不一致
	FaultSampleOffsetOOB    = "SAMPLE_OFFSET_OOB"     // chunk offset/sample 字节范围越出 mdat
	FaultTimescaleInvalid   = "TIMESCALE_INVALID"     // 时基为 0 或换算溢出
	FaultNALLengthInvalid   = "NAL_LENGTH_INVALID"    // AVC 长度前缀与实际样本字节不符
	FaultIDRConflict        = "IDR_CONFLICT"          // stss 同步帧标记与 IDR NAL 核验冲突
	FaultGAPMissingSamples  = "GOP_MISSING_SAMPLES"   // 样本表声明的样本无法从容器取齐
	FaultClockDrift         = "CLOCK_DRIFT"           // 多档共享时钟边界漂移超限
	FaultCheckpointMismatch = "CHECKPOINT_MISMATCH"   // 源/配置哈希变化，拒绝沿用旧检查点
	FaultCheckpointCorrupt  = "CHECKPOINT_CORRUPT"    // 检查点自身损坏
	FaultOutputVerify       = "OUTPUT_VERIFY_FAILED"  // 临时输出校验未通过
	FaultLimitExceeded      = "LIMIT_EXCEEDED"        // 样本总量/盒尺寸/并发等上限被突破
	FaultIO                 = "IO_ERROR"              // 底层读写错误
	FaultArgument           = "ARGUMENT_INVALID"      // 命令行参数错误
	FaultInvariant          = "INVARIANT_VIOLATION"   // 程序内部不变量被破坏
)

// Interval 是媒体时间区间（统一公共时基刻度，闭开区间 [Start, End)）。
type Interval struct {
	Start int64 `json:"start_ticks"`
	End   int64 `json:"end_ticks"`
}

// Fault 携带稳定错误码、首个文件偏移与媒体时间区间，是全管线唯一的
// 结构化错误载体。多个故障用 Faults 聚合，任何非法数据都产生 Fault
// 而不是被静默修正。
type Fault struct {
	Code       string    `json:"fault_code"`
	Message    string    `json:"message"`
	FileOffset int64     `json:"file_offset,omitempty"` // 首个越界/损坏文件偏移，-1 表示不适用
	Interval   *Interval `json:"interval,omitempty"`    // 受影响的媒体时间区间
	SampleIdx  int       `json:"sample_idx,omitempty"` // 首个涉事样本（0 基），-1 表示不适用
}

// SampleIdxUnset / OffsetUnset 是 Fault 字段的“不适用”哨兵。
const (
	SampleIdxUnset = -1
	OffsetUnset    = -1
)

// NewFault 构造一个故障，偏移/样本索引默认为“不适用”。
func NewFault(code, format string, args ...any) *Fault {
	return &Fault{
		Code:       code,
		Message:    fmt.Sprintf(format, args...),
		FileOffset: OffsetUnset,
		SampleIdx:  SampleIdxUnset,
	}
}

// WithOffset 附带首个文件字节偏移。
func (f *Fault) WithOffset(off int64) *Fault { f.FileOffset = off; return f }

// WithSample 附带样本索引。
func (f *Fault) WithSample(i int) *Fault { f.SampleIdx = i; return f }

// WithInterval 附带媒体时间区间。
func (f *Fault) WithInterval(start, end int64) *Fault {
	f.Interval = &Interval{Start: start, End: end}
	return f
}

func (f *Fault) Error() string {
	switch {
	case f.Interval != nil && f.FileOffset >= 0:
		return fmt.Sprintf("%s: %s (offset=%d, ticks=[%d,%d))", f.Code, f.Message, f.FileOffset, f.Interval.Start, f.Interval.End)
	case f.Interval != nil:
		return fmt.Sprintf("%s: %s (ticks=[%d,%d))", f.Code, f.Message, f.Interval.Start, f.Interval.End)
	case f.FileOffset >= 0:
		return fmt.Sprintf("%s: %s (offset=%d)", f.Code, f.Message, f.FileOffset)
	default:
		return fmt.Sprintf("%s: %s", f.Code, f.Message)
	}
}

// Faults 是可聚合的故障集合，本身实现 error。
type Faults []*Fault

func (fs Faults) Error() string {
	if len(fs) == 0 {
		return "no fault"
	}
	return fmt.Sprintf("%d fault(s): first=%s", len(fs), fs[0].Error())
}

// HasCode 报告集合中是否存在指定错误码。
func (fs Faults) HasCode(code string) bool {
	for _, f := range fs {
		if f.Code == code {
			return true
		}
	}
	return false
}

// Codes 返回去重后的错误码列表（保持首次出现顺序）。
func (fs Faults) Codes() []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range fs {
		if !seen[f.Code] {
			seen[f.Code] = true
			out = append(out, f.Code)
		}
	}
	return out
}

// 进程退出码约定（见验收要求）。
const (
	ExitOK              = 0
	ExitGeneralError    = 1 // 参数、I/O 或不变量错误
	ExitMaterialDamaged = 2 // 单素材损坏
	ExitInterrupted     = 75 // 模拟中断（检查点已落盘）
)

// ExitCode 把故障集合映射为进程退出码。素材自身损坏类故障映射为 2，
// 其余故障映射为 1；无故障为 0。中断由调用方单独处理（75）。
func ExitCode(fs Faults) int {
	if len(fs) == 0 {
		return ExitOK
	}
	for _, f := range fs {
		switch f.Code {
		case FaultBoxTruncated, FaultSampleCountOOB, FaultSampleOffsetOOB,
			FaultNALLengthInvalid, FaultIDRConflict, FaultGAPMissingSamples,
			FaultClockDrift:
			return ExitMaterialDamaged
		}
	}
	return ExitGeneralError
}
