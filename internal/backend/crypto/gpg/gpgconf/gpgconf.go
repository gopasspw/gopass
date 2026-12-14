package gpgconf

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const gpgconfTimeout = 10 * time.Second

// Path returns the path to a GPG component.
func Path(key string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gpgconfTimeout)
	defer cancel()

	buf := &bytes.Buffer{}
	cmd := exec.CommandContext(ctx, "gpgconf")
	cmd.Stdout = buf
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return "", err
	}

	return parseGPGConfPath(buf, key)
}

func parseGPGConfPath(buf *bytes.Buffer, key string) (string, error) {
	key = strings.TrimSpace(strings.ToLower(key))
	sc := bufio.NewScanner(buf)
	for sc.Scan() {
		p := strings.Split(strings.TrimSpace(sc.Text()), ":")
		if len(p) < 3 {
			continue
		}
		if key == p[0] {
			return percentDecode(p[2]), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}

	return "", nil
}

// percentDecode decodes gpgconf's percent-escaped output fields (e.g. %3a -> ':',
// %25 -> '%').
func percentDecode(s string) string {
	if !strings.ContainsRune(s, '%') {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2

				continue
			}
		}
		b.WriteByte(s[i])
	}

	return b.String()
}
