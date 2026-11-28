package fault

import (
	"errors"
	"fmt"
	"testing"
)

func TestExitCodes(t *testing.T) {
	cases := map[Class]int{ClassInternal: 1, ClassUsage: 2, ClassInvariant: 3}
	for class, want := range cases {
		if got := class.ExitCode(); got != want {
			t.Fatalf("class %d exit=%d want %d", class, got, want)
		}
	}
	if ExitCode(nil) != 0 {
		t.Fatal("nil error must exit 0")
	}
	if ExitCode(fmt.Errorf("plain")) != 1 {
		t.Fatal("plain error must exit 1")
	}
}

func TestLocatedErrorIsMatchableAndFormatted(t *testing.T) {
	err := At(ClassUsage, CodeBlockAlign, "wav.parse", "/tmp/a.wav", 42, "bad align")
	err = err.Wrap(errors.New("cause")).WithFrame(7)
	if CodeOf(err) != string(CodeBlockAlign) {
		t.Fatalf("code %s", CodeOf(err))
	}
	if Classify(err) != ClassUsage {
		t.Fatal("class")
	}
	if !errors.Is(err, New(ClassUsage, CodeBlockAlign, "", "")) {
		t.Fatal("errors.Is must match on code")
	}
	msg := err.Error()
	for _, want := range []string{"block_align", "/tmp/a.wav", "off=42", "frame=7", "cause"} {
		if !contains(msg, want) {
			t.Fatalf("message %q missing %q", msg, want)
		}
	}
	if !errors.Is(err, errors.Unwrap(err)) {
		t.Fatal("unwrap must expose the cause")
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
