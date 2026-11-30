// Package subtitle 解析 SRT 与 WebVTT 字幕并映射到统一有理数时基。
package subtitle

import (
	"fmt"
	"strconv"
	"strings"

	"archive/internal/clock"
	"archive/internal/timeline"
)

// 输入上限，拒绝超限输入。
const (
	MaxFileSize = 32 << 20 // 32MiB
	MaxCues     = 1 << 20
)

// ParseSRT 解析 SRT 内容。损坏块记录为带行号的 Issue 并跳到下一
// 空行处继续，不中断其余块的解析。
func ParseSRT(data []byte, file, track string) ([]timeline.Event, []timeline.Issue, error) {
	if len(data) > MaxFileSize {
		return nil, nil, fmt.Errorf("subtitle: 文件超限 %d > %d", len(data), MaxFileSize)
	}
	lines := splitLines(string(data))
	var events []timeline.Event
	var issues []timeline.Issue

	i := 0
	for i < len(lines) {
		// 跳到下一个非空行（块起点）。
		if strings.TrimSpace(lines[i]) == "" {
			i++
			continue
		}
		blockStart := i
		var block []string
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			block = append(block, lines[i])
			i++
		}
		ev, issue := parseSRTBlock(block, file, track, blockStart+1)
		if issue != nil {
			issues = append(issues, *issue)
			continue
		}
		events = append(events, *ev)
		if len(events) > MaxCues {
			return nil, nil, fmt.Errorf("subtitle: 字幕条数超限 %d", MaxCues)
		}
	}
	return events, issues, nil
}

// parseSRTBlock 解析一个空行分隔的块：可选序号行、时间行、文本行。
func parseSRTBlock(block []string, file, track string, lineNo int) (*timeline.Event, *timeline.Issue) {
	bad := func(lineOff int, msg string) (*timeline.Event, *timeline.Issue) {
		return nil, &timeline.Issue{
			Kind: timeline.KindParse,
			Pos:  timeline.SourcePos{File: file, Line: lineNo + lineOff, Track: track, Frame: -1},
			Msg:  msg, Recovered: true, // 跳过坏块即恢复
		}
	}
	idx := 0
	var seq int64
	if n, err := strconv.ParseInt(strings.TrimSpace(block[0]), 10, 64); err == nil {
		seq = n
		idx = 1
	}
	if idx >= len(block) || !strings.Contains(block[idx], "-->") {
		return bad(idx, "缺少时间行: "+strings.TrimSpace(block[0]))
	}
	start, end, err := parseTimingLine(block[idx], ',')
	if err != nil {
		return bad(idx, "时间行损坏: "+err.Error())
	}
	text := strings.TrimSpace(strings.Join(block[idx+1:], "\n"))
	return &timeline.Event{
		Track: track, Kind: "subtitle", Start: start, End: end, Text: text, Seq: seq,
		Pos: timeline.SourcePos{File: file, Line: lineNo, Track: track, Frame: -1},
	}, nil
}

// parseTimingLine 解析 "start --> end" 行，时间戳小数分隔符为 sep。
func parseTimingLine(line string, sep byte) (clock.Rational, clock.Rational, error) {
	parts := strings.SplitN(line, "-->", 2)
	if len(parts) != 2 {
		return clock.Rational{}, clock.Rational{}, fmt.Errorf("缺少 -->")
	}
	start, err := parseTimestamp(strings.TrimSpace(parts[0]), sep)
	if err != nil {
		return clock.Rational{}, clock.Rational{}, fmt.Errorf("起点: %w", err)
	}
	// 终点后可能跟 VTT 设置，只取第一个字段。
	endField := strings.Fields(strings.TrimSpace(parts[1]))
	if len(endField) == 0 {
		return clock.Rational{}, clock.Rational{}, fmt.Errorf("缺少终点")
	}
	end, err := parseTimestamp(endField[0], sep)
	if err != nil {
		return clock.Rational{}, clock.Rational{}, fmt.Errorf("终点: %w", err)
	}
	return start, end, nil
}

// parseTimestamp 解析 HH:MM:SS[,.]mmm 或 MM:SS[,.]mmm，支持负值。
func parseTimestamp(s string, sep byte) (clock.Rational, error) {
	neg := false
	if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	}
	s = strings.Replace(s, string(sep), ".", 1)
	hms := strings.Split(s, ":")
	if len(hms) < 2 || len(hms) > 3 {
		return clock.Rational{}, fmt.Errorf("时间戳格式错误 %q", s)
	}
	var nums []int64
	for _, p := range hms[:len(hms)-1] {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			return clock.Rational{}, fmt.Errorf("时间戳格式错误 %q", s)
		}
		nums = append(nums, n)
	}
	secPart := hms[len(hms)-1]
	secStr, fracStr, hasFrac := strings.Cut(secPart, ".")
	sec, err := strconv.ParseInt(secStr, 10, 64)
	if err != nil {
		return clock.Rational{}, fmt.Errorf("时间戳格式错误 %q", s)
	}
	var num int64
	if len(nums) == 2 {
		num = (nums[0]*3600 + nums[1]*60 + sec) * 1000
	} else {
		num = (nums[0]*60 + sec) * 1000
	}
	den := int64(1000)
	if hasFrac {
		frac := fracStr
		if len(frac) > 3 {
			frac = frac[:3] // 毫秒精度足够
		}
		for len(frac) < 3 {
			frac += "0"
		}
		ms, err := strconv.ParseInt(frac, 10, 64)
		if err != nil {
			return clock.Rational{}, fmt.Errorf("毫秒格式错误 %q", s)
		}
		num += ms
	}
	if neg {
		num = -num
	}
	return clock.New(num, den), nil
}

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Split(s, "\n")
}
