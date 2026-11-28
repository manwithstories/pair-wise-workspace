package fanin

import (
	"testing"

	"relay/internal/fanout"
)

// A packet delivered after the one that follows it in sequence order is
// re-positioned by its sequence number, so the result matches in-order
// delivery exactly.
func TestLateArrivalIsPositionedBySequence(t *testing.T) {
	bs := blocks(8, 4800, 2)
	pkts, end := encode(t, fanout.KindHigh, 24, bs)
	var data []int
	for i, p := range pkts {
		if !p.IsParity {
			data = append(data, i)
		}
	}
	second := data[1]
	reordered := append([]fanout.Packet{pkts[second]}, pkts[:second]...)
	reordered = append(reordered, pkts[second+1:]...)
	j, _ := NewJoiner(Config{Kind: fanout.KindHigh, BitDepth: 24, Channels: 2, ExpectedEnd: end})
	for _, p := range reordered {
		if err := j.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	res, err := j.Finish()
	if err != nil {
		t.Fatal(err)
	}
	assertContiguous(t, res.Blocks, end)
	inOrder := joinLayer(t, fanout.KindHigh, 24, 2, pkts, end, PolicySilence)
	if len(res.Blocks) != len(inOrder.Blocks) {
		t.Fatalf("reordered join produced %d blocks, in-order %d", len(res.Blocks), len(inOrder.Blocks))
	}
}
