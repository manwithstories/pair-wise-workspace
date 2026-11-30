package subtitle

import (
	"strings"
	"testing"

	"archive/internal/clock"
)

const sampleSRT = `1
00:00:01,000 --> 00:00:02,500
你好，世界

2
00:00:04,000 --> 00:00:05,000
第二行
带换行

bad block here

4
01:00:00,500 --> 01:00:01,000
一小时处
`

func TestParseSRT(t *testing.T) {
	events, issues, err := ParseSRT([]byte(sampleSRT), "a.srt", "t0")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatalf("events=%d", len(events))
	}
	if events[0].Start != clock.New(1000, 1000) || events[0].End != clock.New(2500, 1000) {
		t.Fatalf("cue0: %v -> %v", events[0].Start, events[0].End)
	}
	if events[1].Text != "第二行\n带换行" {
		t.Fatalf("multiline: %q", events[1].Text)
	}
	if events[2].Start != clock.New(3600500, 1000) {
		t.Fatalf("hour: %v", events[2].Start)
	}
	if len(issues) != 1 || issues[0].Kind != "parse" {
		t.Fatalf("issues=%v", issues)
	}
	if issues[0].Pos.Line != 10 || !strings.Contains(issues[0].Pos.String(), "a.srt:10") {
		t.Fatalf("损坏行定位: %v", issues[0].Pos)
	}
	if !issues[0].Recovered {
		t.Fatal("跳块恢复应标记 recovered")
	}
}

func TestParseSRTBadTimingLine(t *testing.T) {
	data := "7\nnot-a-timing\n文本\n\n8\n00:00:09,000 --> 00:00:10,000\nok\n"
	events, issues, err := ParseSRT([]byte(data), "b.srt", "t1")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Seq != 8 {
		t.Fatalf("events=%v", events)
	}
	if len(issues) != 1 || issues[0].Pos.Line != 2 {
		t.Fatalf("issues=%v", issues)
	}
}

func TestParseSRTLimits(t *testing.T) {
	if _, _, err := ParseSRT(make([]byte, MaxFileSize+1), "x", "t"); err == nil {
		t.Fatal("超限文件应被拒绝")
	}
}

func TestParseTimestampNegative(t *testing.T) {
	r, err := parseTimestamp("-00:00:02,500", ',')
	if err != nil {
		t.Fatal(err)
	}
	if r != clock.New(-2500, 1000) {
		t.Fatalf("got %v", r)
	}
}
