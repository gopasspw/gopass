package fs

import (
	"errors"
	"os"
	"syscall"
)

func notEmptyErr(err error) bool {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err == syscall.ERROR_DIR_NOT_EMPTY
	}

	return false
}
