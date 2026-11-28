package pipeline

import (
	"testing"

	"mediasync/internal/checkpoint"
)

func checkpointLoad(t *testing.T, path string) (*checkpoint.Checkpoint, error) {
	t.Helper()
	return checkpoint.New(path).Load()
}
