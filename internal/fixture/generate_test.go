package fixture

import (
	"os"
	"testing"

	"bcast/internal/ingest"
)

func TestGenerateCleanFixture(t *testing.T) {
	res, err := Generate(Options{Seed: 42, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{res.TSPath, res.TracePath, res.RepairPath, res.SupplierManifestPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("missing %s: %v", p, err)
		}
	}
	if res.DurationUs < 3_500_000 || res.DurationUs > 4_500_000 {
		t.Fatalf("duration %d us", res.DurationUs)
	}
	// The clean trace must play back through the jitter buffer losslessly.
	f, err := os.Open(res.TracePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr, err := ingest.NewTraceReader(f)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := ingest.OpenRepairStore(res.RepairPath)
	if err != nil {
		t.Fatal(err)
	}
	buf := ingest.NewBuffer(64, 4, rep)
	var out [][]byte
	for {
		p, err := tr.Read()
		if err != nil {
			break
		}
		if err := buf.Push(p); err != nil {
			t.Fatal(err)
		}
		for {
			b, err := buf.Pop()
			if err != nil {
				t.Fatal(err)
			}
			if b == nil {
				break
			}
			out = append(out, b)
		}
	}
	rest, err := buf.Flush()
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, rest...)
	var total int
	for _, b := range out {
		total += len(b)
	}
	ts, _ := os.ReadFile(res.TSPath)
	if total != len(ts) {
		t.Fatalf("reassembled %d bytes, want %d", total, len(ts))
	}
}

func TestGenerateFaultCounts(t *testing.T) {
	res, err := Generate(Options{
		Seed:   42,
		Dir:    t.TempDir(),
		Faults: []string{"duplicate", "reorder", "burst-loss", "bandwidth-saw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stats["duplicate_packets"] == 0 || res.Stats["reordered_packets"] == 0 {
		t.Fatalf("stats %+v", res.Stats)
	}
	if res.Stats["burst_missing"] != 2 {
		t.Fatalf("burst_missing %d", res.Stats["burst_missing"])
	}
	// The repair record must hold exactly the lost packets.
	rep, err := ingest.OpenRepairStore(res.RepairPath)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Len() != 2 {
		t.Fatalf("repair entries %d", rep.Len())
	}
}

func TestGenerateDeterministic(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	r1, err := Generate(Options{Seed: 7, Dir: d1, Faults: []string{"duplicate", "reorder"}})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := Generate(Options{Seed: 7, Dir: d2, Faults: []string{"duplicate", "reorder"}})
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := os.ReadFile(r1.TracePath)
	b2, _ := os.ReadFile(r2.TracePath)
	if len(b1) != len(b2) {
		t.Fatal("same seed must produce identical traces")
	}
	for i := range b1 {
		if b1[i] != b2[i] {
			t.Fatal("trace bytes differ for same seed")
		}
	}
}
