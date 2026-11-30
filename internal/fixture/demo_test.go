package fixture

import (
	"bytes"
	"testing"
)

func TestDemoGeneratesSixtySeconds(t *testing.T) {
	data, err := Demo(DemoOptions{DurationSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	// 60s * 4500 B/s of video + 60s * ~1875 B/s of audio is roughly 380 KB.
	if len(data) < 200_000 {
		t.Fatalf("demo too small: %d bytes", len(data))
	}
	if len(data) > 4_000_000 {
		t.Fatalf("demo unexpectedly large: %d bytes", len(data))
	}
}

func TestDemoDeterministic(t *testing.T) {
	a, err := Demo(DemoOptions{DurationSeconds: 10})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Demo(DemoOptions{DurationSeconds: 10})
	if !bytes.Equal(a, b) {
		t.Fatal("demo must be byte-identical for identical options")
	}
}

func TestDemoTruncation(t *testing.T) {
	data, err := Demo(DemoOptions{DurationSeconds: 60, TruncateAt: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 4096 {
		t.Fatalf("len = %d", len(data))
	}
}

func TestChapterList(t *testing.T) {
	b := ChapterList([]ChapterEntry{{Start100ns: 5, Title: "a"}})
	if string(b[4:8]) != "chpl" {
		t.Fatalf("box type = %q", b[4:8])
	}
	if b[12] != 1 { // payload[4] is the count: 8-byte header + 4 FullBox bytes
		t.Fatalf("count byte = %d", b[12])
	}
}
