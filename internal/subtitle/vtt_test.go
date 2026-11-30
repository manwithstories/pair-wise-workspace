package subtitle

import (
	"testing"

	"archive/internal/clock"
)

const sampleVTT = `WEBVTT

NOTE 这是一段注释
不会被解析

cue-1
00:01.000 --> 00:02.500 align:start position:0%
你好

00:00:04.000 --> 00:00:05.000
无标识符 cue

broken
garbage line

00:10.000 --> 00:11.000
恢复后的 cue
`

func TestParseVTT(t *testing.T) {
	events, issues, err := ParseVTT([]byte(sampleVTT), "a.vtt", "t0")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatalf("events=%d", len(events))
	}
	if events[0].Start != clock.New(1000, 1000) || events[0].End != clock.New(2500, 1000) {
		t.Fatalf("cue0: %v -> %v", events[0].Start, events[0].End)
	}
	if events[0].Text != "你好" {
		t.Fatalf("text: %q", events[0].Text)
	}
	if events[1].Start != clock.New(4000, 1000) {
		t.Fatalf("cue1: %v", events[1].Start)
	}
	if len(issues) != 1 || issues[0].Pos.Line != 13 {
		t.Fatalf("issues=%v", issues)
	}
	if !issues[0].Recovered {
		t.Fatal("损坏 cue 应跳块恢复")
	}
}

func TestParseVTTNoHeader(t *testing.T) {
	if _, _, err := ParseVTT([]byte("00:01.000 --> 00:02.000\nx\n"), "b.vtt", "t"); err == nil {
		t.Fatal("缺少 WEBVTT 头应报错")
	}
}

func TestParseVTTBOM(t *testing.T) {
	data := "\ufeffWEBVTT\n\n00:01.000 --> 00:02.000\nok\n"
	events, _, err := ParseVTT([]byte(data), "c.vtt", "t")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("events=%d", len(events))
	}
}

func TestParseVTTLimits(t *testing.T) {
	if _, _, err := ParseVTT(make([]byte, MaxFileSize+1), "x", "t"); err == nil {
		t.Fatal("超限文件应被拒绝")
	}
}
