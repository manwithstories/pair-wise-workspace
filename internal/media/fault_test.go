package media

import "testing"

func TestFaultFormatting(t *testing.T) {
	f := NewFault(FaultBoxTruncated, "mdat ends before declared size").WithOffset(4096)
	if f.FileOffset != 4096 || f.SampleIdx != SampleIdxUnset {
		t.Fatalf("unexpected fault: %+v", f)
	}
	if s := f.Error(); s == "" || !contains(s, FaultBoxTruncated) {
		t.Fatalf("error string missing code: %q", s)
	}
	g := NewFault(FaultNALLengthInvalid, "bad prefix").WithSample(7).WithInterval(100, 200)
	if g.Interval == nil || g.Interval.Start != 100 || g.Interval.End != 200 {
		t.Fatalf("interval not attached: %+v", g)
	}
}

func TestFaultsAggregation(t *testing.T) {
	fs := Faults{
		NewFault(FaultNALLengthInvalid, "x"),
		NewFault(FaultClockDrift, "y"),
		NewFault(FaultNALLengthInvalid, "z"),
	}
	if !fs.HasCode(FaultClockDrift) || fs.HasCode(FaultIO) {
		t.Fatal("HasCode wrong")
	}
	codes := fs.Codes()
	if len(codes) != 2 || codes[0] != FaultNALLengthInvalid || codes[1] != FaultClockDrift {
		t.Fatalf("codes=%v", codes)
	}
	if ExitCode(nil) != ExitOK {
		t.Fatal("nil faults must exit 0")
	}
	if ExitCode(fs) != ExitMaterialDamaged {
		t.Fatal("material faults must exit 2")
	}
	io := Faults{NewFault(FaultIO, "disk")}
	if ExitCode(io) != ExitGeneralError {
		t.Fatal("io faults must exit 1")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
