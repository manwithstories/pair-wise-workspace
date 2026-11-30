package clock

import (
	"testing"

	"archivectl/internal/model"
	"archivectl/internal/rtpf"
)

func sr(ssrc uint32, ntp uint64, ts uint32) *rtpf.Packet {
	return &rtpf.Packet{Kind: rtpf.KindRTCP, SSRC: ssrc, SR: &rtpf.SenderReport{SSRC: ssrc, NTP: ntp, RTPTimestamp: ts}}
}

func ntpFromSec(sec int64, frac uint64) uint64 {
	return uint64(sec)<<32 | frac
}

func TestMapWithSenderReport(t *testing.T) {
	const vssrc = 0x1111
	tl := New([]StreamSpec{{SSRC: vssrc, Kind: Video, Rate: 90000}})
	tl.ObserveSR(sr(vssrc, ntpFromSec(1000, 0), 90_000))
	tl.Finalize()
	s := tl.Map(vssrc, 180_000)
	if !s.Known || s.Uncertain || s.Us != 1_000_000 {
		t.Fatalf("sample = %+v", s)
	}
}

func TestWraparound(t *testing.T) {
	const vssrc = 0x1111
	tl := New([]StreamSpec{{SSRC: vssrc, Kind: Video, Rate: 90000}})
	tl.ObserveSR(sr(vssrc, ntpFromSec(10, 0), 0xFFFFF000))
	a := tl.Map(vssrc, 0x00001000)
	if a.Us != 0x2000*1_000_000/90000 {
		t.Fatalf("wrapped us = %d", a.Us)
	}
	b := tl.Map(vssrc, 0x00001000+90000)
	if b.Us-a.Us != 1_000_000 {
		t.Fatalf("delta = %d", b.Us-a.Us)
	}
}

func TestMissingSenderReportMarksUncertain(t *testing.T) {
	const assrc = 0x2222
	tl := New([]StreamSpec{{SSRC: assrc, Kind: Audio, Rate: 48000}})
	s := tl.Map(assrc, 48000)
	if !s.Uncertain || !s.Known {
		t.Fatalf("sample = %+v", s)
	}
	tl.Finalize()
	iv := tl.UncertainIntervals()
	if len(iv) != 1 || iv[0].ToUs != maxInt {
		t.Fatalf("whole stream uncertain expected, got %+v", iv)
	}
	fl := model.NewFaultLog()
	tl.RaiseMissingFaults(fl)
	if fl.Count(model.ClassMissingRTCP) != 1 {
		t.Fatalf("missing rtcp faults = %d", fl.Count(model.ClassMissingRTCP))
	}
}

const maxInt = int64(^uint64(0) >> 1)

func TestRegionBeforeFirstReport(t *testing.T) {
	tl := New([]StreamSpec{{SSRC: 1, Kind: Video, Rate: 90000}})
	tl.ObserveSR(sr(1, ntpFromSec(100, 0), 0))
	tl.Finalize()
	tl.mu.Lock()
	tl.uncertain = []Interval{{FromUs: 0, ToUs: 1000, Stream: "video", Reason: "test"}}
	tl.mu.Unlock()
	if !tl.IsUncertain(0) || tl.IsUncertain(5000) {
		t.Fatal("interval check failed")
	}
}

func TestTwoStreamsShareEpoch(t *testing.T) {
	tl := New([]StreamSpec{
		{SSRC: 1, Kind: Video, Rate: 90000},
		{SSRC: 2, Kind: Audio, Rate: 48000},
	})
	tl.ObserveSR(sr(2, ntpFromSec(2000, 0), 48_000))
	tl.ObserveSR(sr(1, ntpFromSec(2000, 0), 90_000))
	tl.Finalize()
	v := tl.Map(1, 180_000)
	a := tl.Map(2, 96_000)
	if v.Us != 1_000_000 || a.Us != 1_000_000 {
		t.Fatalf("v=%d a=%d", v.Us, a.Us)
	}
	if len(tl.UncertainIntervals()) != 0 {
		t.Fatalf("no uncertainty expected: %+v", tl.UncertainIntervals())
	}
}

func TestNTPConversion(t *testing.T) {
	if got := NTPToMicros(ntpFromSec(3, 0x80000000)); got != 3_500_000 {
		t.Fatalf("got %d", got)
	}
}
