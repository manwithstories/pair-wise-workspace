package synth

import (
	"bytes"
	"testing"

	"github.com/abema/go-mp4"
)

func TestStssCleanHasAllIDRs(t *testing.T) {
	data, _ := MP4(Spec{Kind: KindClean, SampleN: 24})
	r := bytes.NewReader(data)
	boxes, err := mp4.ExtractBoxesWithPayload(r, nil, []mp4.BoxPath{
		{mp4.BoxTypeMoov(), mp4.BoxTypeTrak(), mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStss()},
	})
	if err != nil {
		t.Fatal(err)
	}
	stss := boxes[0].Payload.(*mp4.Stss)
	want := []uint32{1, 7, 13, 19}
	if stss.EntryCount != 4 || len(stss.SampleNumber) != 4 {
		t.Fatalf("count=%d samples=%v want %v", stss.EntryCount, stss.SampleNumber, want)
	}
	for i, v := range want {
		if stss.SampleNumber[i] != v {
			t.Fatalf("stss[%d]=%d want %d", i, stss.SampleNumber[i], v)
		}
	}
}

func TestStssMisalignFlipsOne(t *testing.T) {
	// 在样本 0 注入错位：IDR 样本 0 被移出 stss，制造声明冲突。
	data, _ := MP4(Spec{Kind: KindClean, SampleN: 24, MisalignEnabled: true, IDRMisalignAt: 0})
	r := bytes.NewReader(data)
	boxes, err := mp4.ExtractBoxesWithPayload(r, nil, []mp4.BoxPath{
		{mp4.BoxTypeMoov(), mp4.BoxTypeTrak(), mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStss()},
	})
	if err != nil {
		t.Fatal(err)
	}
	stss := boxes[0].Payload.(*mp4.Stss)
	// 样本 0 被移除，剩 7/13/19，共 3 项。
	if stss.EntryCount != 3 || len(stss.SampleNumber) != 3 {
		t.Fatalf("misalign count=%d samples=%v want 3", stss.EntryCount, stss.SampleNumber)
	}
	if stss.SampleNumber[0] != 7 {
		t.Fatalf("sample 0 should be removed, got %v", stss.SampleNumber)
	}
}
