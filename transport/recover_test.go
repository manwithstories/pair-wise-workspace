package transport

import (
	"bytes"
	"testing"

	"github.com/clearliu/archivectl/clock"
)

// makeGroups packetizes deterministic payload and returns groups + flat
// packets plus the original bytes for end-to-end comparison.
func makeGroups(t *testing.T, payload []byte, groupSize, pktSize int) ([]*VerificationGroup, []*Packet, []byte) {
	t.Helper()
	pz := NewPacketizer(pktSize, groupSize)
	g1, err := pz.Push(payload)
	if err != nil {
		t.Fatal(err)
	}
	g2, err := pz.Flush()
	if err != nil {
		t.Fatal(err)
	}
	if g2 != nil {
		g1 = append(g1, g2)
	}
	var flat []*Packet
	for _, g := range g1 {
		flat = append(flat, Flatten(g)...)
	}
	return g1, flat, payload
}

func receive(t *testing.T, stream []*Packet, groupSize int, pads map[uint32]int) []byte {
	t.Helper()
	rc := NewReceiver(groupSize)
	for _, p := range stream {
		if err := rc.Ingest(p); err != nil {
			t.Fatalf("ingest: %v", err)
		}
	}
	for gid, pad := range pads {
		rc.SetPadLen(gid, pad)
	}
	res, err := rc.Finalize()
	if err != nil {
		t.Fatalf("finalize: %v", err)
	}
	return Reassemble(res)
}

func TestCleanRoundTrip(t *testing.T) {
	payload := bytes.Repeat([]byte("archive-"), 400)
	groups, flat, orig := makeGroups(t, payload, 4, 64)
	pads := map[uint32]int{}
	for _, g := range groups {
		pads[g.GroupID] = g.PadLen
	}
	got := receive(t, flat, 4, pads)
	if !bytes.Equal(got, orig) {
		t.Fatalf("clean round trip altered %d bytes", len(got))
	}
}

func TestDuplicateAndReorderRecovered(t *testing.T) {
	payload := bytes.Repeat([]byte("reorder-"), 300)
	groups, flat, orig := makeGroups(t, payload, 4, 64)
	inj := NewInjector(42, DamagePlan{
		DuplicateRate: 0.4, ReorderRate: 0.5,
		MaxLossPerGroup: MaxRecoverableLoss,
	})
	damaged := inj.Apply(flat)
	if inj.Stats.Duplicated == 0 || inj.Stats.Reordered == 0 {
		t.Fatalf("plan did not inject duplicates/reorders: %+v", inj.Stats)
	}
	pads := map[uint32]int{}
	for _, g := range groups {
		pads[g.GroupID] = g.PadLen
	}
	got := receive(t, damaged, 4, pads)
	if !bytes.Equal(got, orig) {
		t.Fatalf("duplicate/reorder recovery mismatch")
	}
}

func TestBurstLossUpToTwoRecovered(t *testing.T) {
	payload := bytes.Repeat([]byte("burst-"), 500)
	groups, flat, orig := makeGroups(t, payload, 4, 64)
	inj := NewInjector(7, DefaultRecoverablePlan())
	damaged := inj.Apply(flat)
	if inj.Stats.BurstDrops == 0 {
		t.Fatal("expected forced burst drops")
	}
	pads := map[uint32]int{}
	for _, g := range groups {
		pads[g.GroupID] = g.PadLen
	}
	got := receive(t, damaged, 4, pads)
	if !bytes.Equal(got, orig) {
		t.Fatalf("burst recovery mismatch")
	}
	// Receiver must have reconstructed at least one packet.
	rc := NewReceiver(4)
	for _, p := range damaged {
		_ = rc.Ingest(p)
	}
	for gid, pad := range pads {
		rc.SetPadLen(gid, pad)
	}
	if _, err := rc.Finalize(); err != nil {
		t.Fatal(err)
	}
	if rc.RecoveredCount == 0 {
		t.Fatal("expected recovered packets > 0")
	}
}

func TestOverLimitLossIsUnrecoverableWithAnchor(t *testing.T) {
	payload := bytes.Repeat([]byte("overlimit-"), 500)
	groups, flat, _ := makeGroups(t, payload, 4, 64)
	inj := NewInjector(9, OverLimitPlan())
	damaged := inj.Apply(flat)
	rc := NewReceiver(4)
	var ingested int
	for _, p := range damaged {
		if err := rc.Ingest(p); err != nil {
			t.Fatal(err)
		}
		ingested++
	}
	for _, g := range groups {
		rc.SetPadLen(g.GroupID, g.PadLen)
	}
	results, err := rc.Finalize()
	f := clock.AsFault(err)
	if f == nil || f.Class != clock.FaultUnrecoverable {
		t.Fatalf("want unrecoverable fault, got %v", err)
	}
	if rc.FirstFailure < 0 {
		t.Fatal("first failure offset not anchored")
	}
	// Earlier, healthy groups must still be committed.
	if len(results) == 0 {
		t.Fatal("expected committed groups before the failure boundary")
	}
	_ = ingested
}

func TestSameSeedProducesSameDamage(t *testing.T) {
	payload := bytes.Repeat([]byte("determinism-"), 200)
	_, flat, _ := makeGroups(t, payload, 4, 64)
	run := func() []uint32 {
		inj := NewInjector(19, DefaultRecoverablePlan())
		out := inj.Apply(flat)
		seqs := make([]uint32, len(out))
		for i, p := range out {
			seqs[i] = p.Seq
		}
		return seqs
	}
	first, second := run(), run()
	if len(first) != len(second) {
		t.Fatal("seeded runs differ in length")
	}
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("seeded runs diverge at %d: %d vs %d", i, first[i], second[i])
		}
	}
}

func TestDuplicateIngestNotDoubleCounted(t *testing.T) {
	payload := bytes.Repeat([]byte("dup-"), 100)
	groups, flat, orig := makeGroups(t, payload, 4, 64)
	// Manually duplicate every packet to stress the dedupe path.
	withDups := make([]*Packet, 0, len(flat)*2)
	for _, p := range flat {
		withDups = append(withDups, p, p)
	}
	pads := map[uint32]int{}
	for _, g := range groups {
		pads[g.GroupID] = g.PadLen
	}
	rc := NewReceiver(4)
	for _, p := range withDups {
		if err := rc.Ingest(p); err != nil {
			t.Fatal(err)
		}
	}
	for gid, pad := range pads {
		rc.SetPadLen(gid, pad)
	}
	res, err := rc.Finalize()
	if err != nil {
		t.Fatal(err)
	}
	if rc.DuplicateCount != len(flat) {
		t.Fatalf("duplicate count = %d, want %d", rc.DuplicateCount, len(flat))
	}
	if !bytes.Equal(Reassemble(res), orig) {
		t.Fatal("duplicated ingest corrupted reassembly")
	}
}

func TestGFAlgebraRoundTrip(t *testing.T) {
	// Directly verify a two-erasure reconstruction on known packets.
	data := [][]byte{
		{1, 2, 3, 4}, {5, 6, 7, 8}, {9, 10, 11, 12}, {13, 14, 15, 16},
	}
	parity, err := EncodeParity(data, 2)
	if err != nil {
		t.Fatal(err)
	}
	want0, want1 := append([]byte(nil), data[1]...), append([]byte(nil), data[3]...)
	corrupt := make([][]byte, 4)
	corrupt[0], corrupt[2] = append([]byte(nil), data[0]...), append([]byte(nil), data[2]...)
	present := []bool{true, false, true, false}
	rec, err := Recover(corrupt, parity, present)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rec[1], want0) || !bytes.Equal(rec[3], want1) {
		t.Fatalf("two-erasure recovery wrong: %v / %v", rec[1], rec[3])
	}
}
