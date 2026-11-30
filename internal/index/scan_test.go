package index

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, root, name, content string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanSaveLoadStale(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.srt", "1\n00:00:01,000 --> 00:00:02,000\nx\n")
	writeFile(t, root, "b.vtt", "WEBVTT\n")

	idx, err := Scan(root, []string{"a.srt", "b.vtt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Files) != 2 || idx.Files[0].Kind != "srt" || idx.Files[1].Kind != "vtt" {
		t.Fatalf("entries=%v", idx.Files)
	}
	if stale, _ := idx.Stale(root); stale {
		t.Fatal("新索引不应过期")
	}

	ip := filepath.Join(root, "index.json")
	if err := idx.Save(ip); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(ip)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Files) != 2 {
		t.Fatalf("loaded=%v", loaded.Files)
	}

	// 修改输入后摘要变化，索引应判定过期。
	writeFile(t, root, "a.srt", "changed")
	stale, reasons := loaded.Stale(root)
	if !stale || len(reasons) == 0 {
		t.Fatal("摘要变化应判定过期")
	}
	t.Logf("stale reasons: %v", reasons)
}

func TestStaleMissingFile(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.srt", "x")
	idx, err := Scan(root, []string{"a.srt"})
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(root, "a.srt"))
	stale, reasons := idx.Stale(root)
	if !stale || len(reasons) != 1 {
		t.Fatalf("缺失文件应过期: %v", reasons)
	}
}

func TestValidatePath(t *testing.T) {
	for _, bad := range []string{"../etc/passwd", "/abs/path", "a/../../b", ""} {
		if err := ValidatePath(bad); err == nil {
			t.Fatalf("应拒绝 %q", bad)
		}
	}
	for _, ok := range []string{"a.srt", "sub/dir/b.vtt"} {
		if err := ValidatePath(ok); err != nil {
			t.Fatalf("应接受 %q: %v", ok, err)
		}
	}
}

func TestDigestDeterministic(t *testing.T) {
	if DigestBytes([]byte("abc")) != DigestBytes([]byte("abc")) {
		t.Fatal("摘要应确定")
	}
	if DigestBytes([]byte("abc")) == DigestBytes([]byte("abd")) {
		t.Fatal("不同内容摘要应不同")
	}
}
