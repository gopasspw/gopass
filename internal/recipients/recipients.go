// Package recipients provides a datastruct for managing for managinig recipients.
// It also provides methods for marshalling and unmarshalling the recipients.
package recipients

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"

	"github.com/gopasspw/gopass/pkg/set"
)

// Recipients is a list of Key IDs. It will try to retain the file as much as possible while manipulating the recipients.
type Recipients struct {
	r   map[string]bool
	raw strings.Builder
}

// New creates a new list of Key IDs.
func New() *Recipients {
	return &Recipients{
		r:   make(map[string]bool, 4),
		raw: strings.Builder{},
	}
}

// Len returns the number of recipients.
func (r *Recipients) Len() int {
	if r == nil {
		return 0
	}

	return len(r.r)
}

// IDs returns the key IDs.
func (r *Recipients) IDs() []string {
	return set.SortedKeys(r.r)
}

// Add adds a new recipients. It returns true if the recipient was added.
func (r *Recipients) Add(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" || strings.HasPrefix(key, "-") || strings.ContainsFunc(key, isFormatting) {
		return false
	}
	if _, found := r.r[key]; found {
		return false
	}

	r.r[key] = true

	return true
}

// Remove deletes an existing recipient. It returns true if the recipients
// was present and got removed.
func (r *Recipients) Remove(key string) bool {
	key = strings.TrimSpace(key)
	if _, found := r.r[key]; !found {
		return false
	}

	delete(r.r, key)

	return true
}

// Has returns true if the recipient is found.
func (r *Recipients) Has(key string) bool {
	key = strings.TrimSpace(key)
	_, found := r.r[key]

	return found
}

// Marshal all in memory Recipients line by line to []byte.
func (r *Recipients) Marshal() []byte {
	if len(r.r) == 0 {
		return []byte("\n")
	}

	seen := make(map[string]bool, len(r.r))

	out := bytes.Buffer{}
	s := bufio.NewScanner(strings.NewReader(r.raw.String()))
	for s.Scan() {
		line := strings.TrimSpace(s.Text())

		// pass through comments
		if strings.HasPrefix(line, "#") || line == "" {
			out.WriteString(line)
			out.WriteString("\n")

			continue
		}

		key := line
		// trim any trailing comments
		if before, _, ok := strings.Cut(line, "#"); ok {
			key = strings.TrimSpace(before)
		}

		// skip deleted IDs
		if _, found := r.r[key]; !found {
			continue
		}

		out.WriteString(line)
		out.WriteString("\n")

		seen[key] = true
	}

	// add new keys
	for _, k := range set.SortedKeys(r.r) {
		// added before
		if _, found := seen[k]; found {
			continue
		}

		out.WriteString(k)
		out.WriteString("\n")

		seen[k] = true
	}

	return out.Bytes()
}

// Hash returns the hex encoded SHA256 sum of the recipients.
func (r *Recipients) Hash() string {
	h := sha256.New()
	_, _ = h.Write(r.Marshal())

	return hex.EncodeToString(h.Sum(nil))
}

// isFormatting reports whether r is a control or bidirectional formatting
// character. No recipient ID contains one, and it would garble the ID on display.
func isFormatting(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
}

// Unmarshal Recipients line by line from a io.Reader. Handles Unix, Windows and Mac line endings.
func Unmarshal(buf []byte) *Recipients {
	in := strings.ReplaceAll(string(buf), "\r", "\n")

	r := New()
	s := bufio.NewScanner(strings.NewReader(in))
	for s.Scan() {
		line := s.Text()

		r.raw.WriteString(line)
		r.raw.WriteString("\n")

		line = strings.TrimSpace(line)

		// skip comments
		if strings.HasPrefix(line, "#") {
			continue
		}

		// trim trailing comments
		key := line
		if before, _, ok := strings.Cut(line, "#"); ok {
			key = strings.TrimSpace(before)
		}

		if len(key) < 1 || strings.HasPrefix(key, "-") || strings.ContainsFunc(key, isFormatting) {
			continue
		}

		r.r[key] = true
	}

	return r
}
