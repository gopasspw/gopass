package debug

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// openLogFile opens the debug log for appending. It creates a missing file
// with mode 0600. An existing file must be a regular file, not a symlink, and
// pass the platform's ownership check.
func openLogFile(name string) (*os.File, error) {
	if err := checkLogFilePath(name); err != nil {
		return nil, err
	}

	f, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND|os.O_CREATE|os.O_EXCL|openFlags, 0o600) //nolint:gosec // G703: user-configured debug log opened with O_EXCL|O_NOFOLLOW|O_NONBLOCK|0600
	if err == nil {
		return f, nil
	}

	if !errors.Is(err, fs.ErrExist) {
		return nil, err
	}

	f, err = os.OpenFile(name, os.O_WRONLY|os.O_APPEND|openFlags, 0) //nolint:gosec // G703: existing debug log verified for regular file and ownership after open
	if err != nil {
		return nil, err
	}

	if err := checkLogFile(f); err != nil {
		_ = f.Close()

		return nil, err
	}

	return f, nil
}

func checkLogFile(f *os.File) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}

	if !fi.Mode().IsRegular() {
		return fmt.Errorf("not a regular file")
	}

	return restrictToUser(f, fi)
}
