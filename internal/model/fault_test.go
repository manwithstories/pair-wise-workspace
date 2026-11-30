package model

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
)

func TestSeverityDefaults(t *testing.T) {
	if ClassMissingRTCP.DefaultSeverity() != SeverityRecoverable {
		t.Fatal("missing rtcp must be recoverable")
	}
	if ClassDiskFull.DefaultSeverity() != SeverityUnrecoverable {
		t.Fatal("disk full must be unrecoverable")
	}
	if ClassIllegalLength.DefaultSeverity() != SeverityUnrecoverable {
		t.Fatal("illegal length must be unrecoverable")
	}
}

func TestFaultLogBoundedAndSorted(t *testing.T) {
	l := NewFaultLog()
	seq := uint64(7)
	for i := 0; i < 100; i++ {
		l.Add(NewFault(ClassDroppedPacket, &seq, fmt.Sprintf("drop %d", i)))
	}
	l.Add(NewFault(ClassTruncatedTail, nil, "tail"))
	snap := l.Snapshot()
	if snap.Counts[string(ClassDroppedPacket)] != 100 {
		t.Fatalf("counts = %v", snap.Counts)
	}
	if len(snap.Samples[string(ClassDroppedPacket)]) != maxSamplesPerClass {
		t.Fatalf("samples not bounded: %d", len(snap.Samples[string(ClassDroppedPacket)]))
	}
	if l.Total() != 101 {
		t.Fatalf("total = %d", l.Total())
	}
}

func TestClassifyIO(t *testing.T) {
	f := ClassifyIO(syscall.ENOSPC, nil, "write")
	if f.Class != ClassDiskFull || f.Severity != SeverityUnrecoverable {
		t.Fatalf("unexpected: %+v", f)
	}
	if ClassifyIO(errors.New("x"), nil, "").Class != ClassIOError {
		t.Fatal("generic io error misclassified")
	}
}

func TestExitCodes(t *testing.T) {
	if ExitCode(nil) != ExitOK {
		t.Fatal("nil")
	}
	if ExitCode(ErrPaused) != ExitPaused {
		t.Fatal("paused")
	}
	ue := &UnrecoverableError{Fault: NewFault(ClassIllegalLength, nil, "bad")}
	if ExitCode(ue) != ExitUnrecoverable {
		t.Fatal("unrecoverable")
	}
	if ExitCode(errors.New("boom")) != ExitInternal {
		t.Fatal("internal")
	}
}

func TestBareFaultSeverityDrivesExitCode(t *testing.T) {
	disk := ClassifyIO(syscall.ENOSPC, nil, "write")
	if !IsUnrecoverable(disk) {
		t.Fatal("disk-full fault must be unrecoverable")
	}
	if ExitCode(disk) != ExitUnrecoverable {
		t.Fatalf("disk-full exit = %d", ExitCode(disk))
	}
	ioErr := ClassifyIO(errors.New("x"), nil, "y")
	if IsUnrecoverable(ioErr) {
		t.Fatal("generic io error must stay recoverable")
	}
}
