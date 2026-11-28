package media

import (
	"os"
	"testing"

	"github.com/asticode/go-astiav"
)

// TestMain silences libav's C-level logging so deterministic Go test output
// is not flooded with encoder statistics or expected corruption diagnostics.
func TestMain(m *testing.M) {
	astiav.SetLogLevel(astiav.LogLevelQuiet)
	os.Exit(m.Run())
}
