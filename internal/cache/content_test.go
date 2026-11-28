package cache

import (
	"os"
	"path/filepath"
	"testing"

	"mediasync/internal/model"
)

func sampleEvents() []model.Event {
	return []model.Event{
		{Kind: model.KindID3, Track: "id3", Source: "a.bin", StartTick: 1, EndTick: 1,
			Origin: model.ByteRange{Offset: 0, Length: 5}},
		{Kind: model.KindEMSG, Track: "emsg", Source: "a.bin", StartTick: 9, EndTick: 12,
			Text: "x"},
	}
}

func testFingerprint() Fingerprint {
	return Fingerprint{
		SourceHash:    HashBytes([]byte("source-bytes")),
		OriginID:      "workstation-7/track-1",
		ParserVersion: "id3/v1",
		TimebaseCfg:   "grid=90000;src=48000",
	}
}

func TestPutAndLookupRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	fp := testFingerprint()
	if _, err := s.Put(fp, sampleEvents()); err != nil {
		t.Fatal(err)
	}
	got, err := s.Lookup(fp)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got.Events) != 2 {
		t.Fatalf("lookup failed: %+v", got)
	}
	if got.ResultHash != HashEvents(sampleEvents()) {
		t.Fatal("result hash mismatch")
	}
}

func TestLookupMissingReturnsNil(t *testing.T) {
	s, _ := Open(t.TempDir())
	got, err := s.Lookup(testFingerprint())
	if err != nil || got != nil {
		t.Fatalf("missing entry must be (nil,nil), got %v %v", got, err)
	}
}

func TestFingerprintChangesInvalidate(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	fp := testFingerprint()
	if _, err := s.Put(fp, sampleEvents()); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*Fingerprint){
		"source hash":    func(f *Fingerprint) { f.SourceHash = HashBytes([]byte("changed")) },
		"origin id":      func(f *Fingerprint) { f.OriginID = "other-station" },
		"parser version": func(f *Fingerprint) { f.ParserVersion = "id3/v2" },
		"timebase":       func(f *Fingerprint) { f.TimebaseCfg = "grid=90000;src=44100" },
	}
	for name, mutate := range cases {
		alt := fp
		mutate(&alt)
		// Different fingerprint -> different key -> plain miss.
		if got, _ := s.Lookup(alt); got != nil {
			t.Fatalf("%s: altered fingerprint must not hit", name)
		}
	}
}

func TestTamperedPayloadQuarantined(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	fp := testFingerprint()
	if _, err := s.Put(fp, sampleEvents()); err != nil {
		t.Fatal(err)
	}
	p, _ := s.path(Key(fp))
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt a payload byte inside the JSON.
	corrupt := append([]byte(nil), raw...)
	corrupt[len(corrupt)-20] = '9'
	if err := os.WriteFile(p, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = s.Lookup(fp)
	if err == nil {
		t.Fatal("tampered entry must be rejected")
	}
	// The bad entry is quarantined, not silently left in place.
	if _, err := os.Stat(p + ".bad"); os.IsNotExist(err) {
		t.Fatal("quarantine file missing")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("corrupt entry must be removed from the active path")
	}
}

func TestAtomicWriteLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	if _, err := s.Put(testFingerprint(), sampleEvents()); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == "" || e.Name()[0] == '.' {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestKeyIsBareHexAndStable(t *testing.T) {
	fp := testFingerprint()
	k1, k2 := Key(fp), Key(fp)
	if k1 != k2 || len(k1) != 64 {
		t.Fatalf("key unstable or wrong length: %s", k1)
	}
	s, _ := Open(t.TempDir())
	// Even a malicious-looking fingerprint collapses to a bare hex content
	// address, so no path component can ever reach the file system.
	evil := fp
	evil.OriginID = "../../../etc/passwd"
	if _, err := s.Lookup(evil); err != nil {
		t.Fatalf("hashed key must be safe: %v", err)
	}
	// The path guard still rejects a directly supplied non-hex key.
	if _, err := s.path("../escape"); err == nil {
		t.Fatal("non-hex key must be rejected")
	}
	if _, err := s.path("abc"); err == nil {
		t.Fatal("short key must be rejected")
	}
}

func TestDifferentEventsDifferentHash(t *testing.T) {
	a := sampleEvents()
	b := sampleEvents()
	b[0].StartTick = 2
	if HashEvents(a) == HashEvents(b) {
		t.Fatal("changed events must change hash")
	}
}
