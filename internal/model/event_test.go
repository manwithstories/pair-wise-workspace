package model

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestEventValidate(t *testing.T) {
	ok := Event{Kind: KindID3, StartTick: 10, EndTick: 10, Source: "a.bin", Track: "id3"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("point event for id3 must be legal: %v", err)
	}
	inverted := Event{Kind: KindChapter, StartTick: 11, EndTick: 10, Source: "a.bin", Track: "ch"}
	err := inverted.Validate()
	var me *Error
	if !errors.As(err, &me) || me.Code != ErrCodeInvalidEvent {
		t.Fatalf("got %v", err)
	}
	zeroSub := Event{Kind: KindSubtitle, StartTick: 5, EndTick: 5, Source: "a.bin", Track: "sub"}
	err = zeroSub.Validate()
	if !errors.As(err, &me) || me.Code != ErrCodeZeroDuration {
		t.Fatalf("zero-duration subtitle must report ZERO_DURATION_SUBTITLE, got %v", err)
	}
	if me.BadByte != 0 {
		t.Fatalf("bad byte must point at record origin, got %d", me.BadByte)
	}
	goodSub := Event{Kind: KindSubtitle, StartTick: 5, EndTick: 6, Source: "a.bin", Track: "sub"}
	if err := goodSub.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestErrorTextCarriesMaterialTrackAndByte(t *testing.T) {
	e := ByteError(ErrCodeTruncatedFrame, "show/emsg.bin", "emsg", 128, 73, "frame header cut short")
	s := e.Error()
	for _, want := range []string{"TRUNCATED_FRAME", "emsg.bin", "emsg", "byte=73"} {
		if !strings.Contains(s, want) {
			t.Fatalf("error %q missing %q", s, want)
		}
	}
	if e.ExitCode() != 3 {
		t.Fatalf("truncated frame exit code = %d, want 3", e.ExitCode())
	}
}

func TestExitCodeMapping(t *testing.T) {
	cases := map[ErrorCode]int{
		ErrCodeArgument:     2,
		ErrCodePathEscape:   2,
		ErrCodeTruncatedFrame: 3,
		ErrCodeZeroTimescale: 3,
		ErrCodeInvalidSEI:   3,
		ErrCodeZeroDuration: 3,
		ErrCodeHashMismatch: 4,
		ErrCodeCheckpoint:   4,
		ErrCodeAlignment:    4,
		ErrCodeInterrupted:  75,
	}
	for code, want := range cases {
		if got := (&Error{Code: code}).ExitCode(); got != want {
			t.Errorf("%s -> %d, want %d", code, got, want)
		}
	}
}

func TestValidateRecordLength(t *testing.T) {
	if err := ValidateRecordLength("f", "t", 10, 10, 0); err != nil {
		t.Fatalf("exact-fit record must pass: %v", err)
	}
	err := ValidateRecordLength("f", "t", MaxMetadataBytes+1, MaxMetadataBytes+1, 0)
	var me *Error
	if !errors.As(err, &me) || me.Code != ErrCodeOversize {
		t.Fatalf("oversize must be rejected, got %v", err)
	}
	err = ValidateRecordLength("f", "t", 8, 5, 70)
	if !errors.As(err, &me) || me.Code != ErrCodeTruncatedFrame {
		t.Fatalf("overrun must be truncated-frame, got %v", err)
	}
	if me.BadByte != 75 || me.ExpectedByte != 78 {
		t.Fatalf("got bad=%d expected=%d, want 75/78", me.BadByte, me.ExpectedByte)
	}
	if err := ValidateRecordLength("f", "t", -1, 10, 0); err == nil {
		t.Fatal("negative length must be rejected")
	}
}

func TestAsErrorUnwraps(t *testing.T) {
	inner := NewError(ErrCodeBadMagic, "f", "t", "nope")
	wrapped := fmt.Errorf("outer: %w", inner)
	me, ok := AsError(wrapped)
	if !ok || me.Code != ErrCodeBadMagic {
		t.Fatal("AsError must traverse wrapping")
	}
	if _, ok := AsError(errors.New("plain")); ok {
		t.Fatal("plain error must not be classified as model error")
	}
}
