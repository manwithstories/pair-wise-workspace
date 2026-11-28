package pipeline

import (
	"errors"

	"archivist/internal/model"
)

// classified carries an explicit process exit code alongside the fault.
type classified struct {
	code int
	err  error
}

func (c classified) Error() string { return c.err.Error() }
func (c classified) Unwrap() error { return c.err }

// Code returns the process exit code implied by a pipeline failure.
func Code(err error) int {
	var c classified
	if errors.As(err, &c) {
		return c.code
	}
	return ExitInvalidInput
}

// classifyError maps cross-module fault codes to the documented exit codes.
func classifyError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, model.ErrClock), errors.Is(err, model.ErrBoundary):
		return classified{code: ExitClockBoundary, err: err}
	case errors.Is(err, model.ErrUnrecoverable):
		return classified{code: ExitUnrecovered, err: err}
	default:
		// Invalid input, traversal, limits, illegal records, unknown tracks,
		// duplicate ids, index conflicts and journal corruption are all
		// parameter/format class failures.
		return classified{code: ExitInvalidInput, err: err}
	}
}
