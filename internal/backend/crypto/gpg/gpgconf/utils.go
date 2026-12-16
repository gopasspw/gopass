package gpgconf

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// GPGOpts parses extra GPG options from the environment.
func GPGOpts() []string {
	for _, en := range []string{"GOPASS_GPG_OPTS", "PASSWORD_STORE_GPG_OPTS"} {
		if opts := os.Getenv(en); opts != "" {
			return strings.Fields(opts)
		}
	}

	return nil
}

// gpgConfigLoc returns the location of the GPG config file.
func gpgConfigLoc() string {
	if sv := os.Getenv("GNUPGHOME"); sv != "" {
		return filepath.Join(sv, "gpg.conf")
	}

	uhd, err := os.UserHomeDir()
	if err != nil || uhd == "" {
		return ""
	}

	return filepath.Join(uhd, ".gnupg", "gpg.conf")
}

// Config returns the GPG config file.
func Config() (map[string]string, error) {
	loc := gpgConfigLoc()
	if loc == "" {
		return nil, os.ErrNotExist
	}

	fh, err := os.Open(loc)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = fh.Close()
	}()

	return parseGpgConfig(fh)
}

func parseGpgConfig(fh io.Reader) (map[string]string, error) {
	vals := make(map[string]string, 20)
	scanner := bufio.NewScanner(fh)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		// ignore empty lines and comments
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		idx := strings.IndexAny(line, " \t")
		if idx < 0 {
			// Bare valueless directive (e.g. throw-keyids, use-agent, no-comments).
			vals[line] = ""

			continue
		}
		vals[line[:idx]] = strings.TrimSpace(line[idx+1:])
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return vals, nil
}
