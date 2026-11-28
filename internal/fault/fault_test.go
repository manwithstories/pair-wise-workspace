package fault

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestKindExitCodes(t *testing.T) {
	cases := map[Kind]int{
		KindUnknown:   1,
		KindFormat:    2,
		KindConflict:  3,
		KindVerify:    4,
		KindInterrupt: 75,
	}
	for k, want := range cases {
		if got := ExitCode(&Error{Kind: k}); got != want {
			t.Fatalf("kind %v exit=%d want %d", k, got, want)
		}
	}
	if ExitCode(nil) != 0 {
		t.Fatal("nil must be success")
	}
}

func TestWrappedKindSurvivesWrapping(t *testing.T) {
	base := &Error{Kind: KindConflict, Stage: "recover", Message: "x"}
	wrapped := fmt.Errorf("outer: %w", base)
	if KindOf(wrapped) != KindConflict {
		t.Fatalf("kind=%v", KindOf(wrapped))
	}
	if ExitCode(wrapped) != 3 {
		t.Fatalf("exit=%d", ExitCode(wrapped))
	}
	var target *Error
	if !errors.As(wrapped, &target) || target.Stage != "recover" {
		t.Fatal("errors.As must reach the typed error")
	}
}

func TestErrorRenderingIncludesOffset(t *testing.T) {
	e := &Error{Kind: KindFormat, Stage: "riff", Copy: "primary", Message: "bad chunk", Offset: 4096, HasOff: true}
	s := e.Error()
	for _, want := range []string{"format:", "stage=riff", "copy=primary", "byte_offset=4096", "bad chunk"} {
		if !strings.Contains(s, want) {
			t.Fatalf("error %q missing %q", s, want)
		}
	}
}

func TestCodeAt(t *testing.T) {
	err := CodeAt("riff", "truncated", 8, "short")
	if CodeOf(err) != "truncated" {
		t.Fatalf("code=%q", CodeOf(err))
	}
	if ExitCode(err) != 2 {
		t.Fatalf("exit=%d", ExitCode(err))
	}
	if CodeOf(errors.New("plain")) != "" {
		t.Fatal("plain errors carry no code")
	}
}

func TestNonTypedErrorIsUnknown(t *testing.T) {
	if KindOf(errors.New("boom")) != KindUnknown {
		t.Fatal("plain errors must map to unknown")
	}
	if ExitCode(errors.New("boom")) != 1 {
		t.Fatal("plain errors exit 1")
	}
}

func TestInterrupt(t *testing.T) {
	if ExitCode(Interrupt("commit", "stop")) != 75 {
		t.Fatal("interrupt must exit 75")
	}
}

func TestNilError(t *testing.T) {
	if KindOf(nil) != KindUnknown || ExitCode(nil) != 0 {
		t.Fatal("nil handling")
	}
}
