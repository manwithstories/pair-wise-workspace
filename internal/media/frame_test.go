package media

import (
	"strings"
	"testing"
)

func TestSafeRelativePath(t *testing.T) {
	good := []string{"a.png", "v1/0001.png", "nested/deep/x.jpg"}
	for _, p := range good {
		if err := SafeRelativePath(p); err != nil {
			t.Errorf("%q rejected: %v", p, err)
		}
	}
	bad := []string{"", "/etc/passwd", "../x", "a/../../b", "a//b", "./x", ".", "..", "a\\b", "a/./b"}
	for _, p := range bad {
		err := SafeRelativePath(p)
		f, ok := AsFault(err)
		if !ok || f.Code != FaultUnsafePath {
			t.Errorf("%q: want unsafe_path, got %v", p, err)
		}
	}
}

func TestFrameRefValidate(t *testing.T) {
	good := FrameRef{Track: "v1", Sequence: 0, TimestampNs: 0, Width: 8, Height: 8,
		SHA256: strings.Repeat("a", 64), Source: "v1/0000.png"}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid frame rejected: %v", err)
	}
	bad := []struct {
		mutate func(*FrameRef)
		code   FaultCode
	}{
		{func(r *FrameRef) { r.Track = " " }, FaultInvalidManifest},
		{func(r *FrameRef) { r.Sequence = -1 }, FaultInvalidManifest},
		{func(r *FrameRef) { r.TimestampNs = -5 }, FaultTimeRegression},
		{func(r *FrameRef) { r.Source = "../evil" }, FaultUnsafePath},
		{func(r *FrameRef) { r.Width = 0 }, FaultDimensionMismatch},
		{func(r *FrameRef) { r.Height = MaxDimension + 1 }, FaultFrameTooLarge},
		{func(r *FrameRef) { r.SHA256 = "ABC" }, FaultHashMismatch},
		{func(r *FrameRef) { r.SHA256 = strings.ToUpper(r.SHA256) }, FaultHashMismatch},
	}
	for i, tc := range bad {
		r := good
		tc.mutate(&r)
		err := r.Validate()
		f, ok := AsFault(err)
		if !ok || f.Code != tc.code {
			t.Errorf("case %d: want %s got %v", i, tc.code, err)
		}
	}
}

func TestCheckDimensionsBudget(t *testing.T) {
	if err := CheckDimensions(2048, 2048); err != nil {
		t.Fatalf("2048^2 should fit 16MiB: %v", err)
	}
	err := CheckDimensions(4096, 4096)
	f, ok := AsFault(err)
	if !ok || f.Code != FaultBudgetExceeded {
		t.Fatalf("4096^2 should exceed budget: %v", err)
	}
}
