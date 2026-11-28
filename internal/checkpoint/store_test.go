package checkpoint

import (
	"os"
	"path/filepath"
	"testing"

	"mediasync/internal/model"
)

var order = []string{model.StageParse, model.StageAlign, model.StageManifest}

func freshCP() *Checkpoint {
	return &Checkpoint{
		RunID:     "run-1",
		InputHash: "abc",
		ParamsHash: "def",
		Stages:    map[string]*Stage{},
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := New(path)
	cp := freshCP()
	cp.MarkStage(model.StageParse, StatusVerified, "h1", 100)
	cp.MarkStage(model.StageAlign, StatusVerified, "h2", 200)
	if err := s.Save(cp); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.RunID != "run-1" || got.LastVerified != model.StageAlign {
		t.Fatalf("loaded state wrong: %+v", got)
	}
	if !got.IsVerified(model.StageParse) || got.IsVerified(model.StageManifest) {
		t.Fatal("verification flags wrong")
	}
	if vs := got.VerifiedStages(order); len(vs) != 2 || vs[0] != model.StageParse {
		t.Fatalf("verified stages %v", vs)
	}
}

func TestLoadMissingIsClean(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "absent.json"))
	cp, err := s.Load()
	if err != nil || cp != nil {
		t.Fatalf("missing checkpoint must be (nil,nil), got %v %v", cp, err)
	}
}

func TestCorruptCheckpointQuarantined(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	_, err := s.Load()
	me, ok := model.AsError(err)
	if !ok {
		t.Fatalf("want model error, got %T %v", err, err)
	}
	if me.Code != model.ErrCodeCheckpoint || me.ExitCode() != 4 {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(path + ".bad"); os.IsNotExist(err) {
		t.Fatal("corrupt checkpoint must be quarantined")
	}
}

func TestRollbackToTrustedPrefix(t *testing.T) {
	cp := freshCP()
	cp.MarkStage(model.StageParse, StatusVerified, "h1", 1)
	cp.MarkStage(model.StageAlign, StatusVerified, "h2", 2)
	cp.MarkStage(model.StageManifest, StatusFailed, "", 3)
	cp.Rollback(model.StageAlign, order)
	if !cp.IsVerified(model.StageParse) {
		t.Fatal("parse must stay verified")
	}
	if cp.IsVerified(model.StageAlign) || cp.Stages[model.StageAlign].Status != StatusPending {
		t.Fatal("align must roll back to pending")
	}
	if cp.LastVerified != model.StageParse {
		t.Fatalf("last verified %s", cp.LastVerified)
	}
}

func TestAtomicSaveNoTempLeak(t *testing.T) {
	dir := t.TempDir()
	s := New(filepath.Join(dir, "cp.json"))
	for i := 0; i < 5; i++ {
		cp := freshCP()
		cp.MarkStage(model.StageParse, StatusVerified, "h", int64(i))
		if err := s.Save(cp); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name()[0] == '.' {
			t.Fatalf("temp file leaked: %s", e.Name())
		}
	}
}

func TestMarkRunningThenVerified(t *testing.T) {
	cp := freshCP()
	cp.MarkStage(model.StageParse, StatusRunning, "", 1)
	if cp.IsVerified(model.StageParse) {
		t.Fatal("running is not verified")
	}
	cp.MarkStage(model.StageParse, StatusVerified, "h", 2)
	if !cp.IsVerified(model.StageParse) || cp.LastVerified != model.StageParse {
		t.Fatal("verified transition failed")
	}
}
