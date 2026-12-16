package secparse

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"strings"

	"github.com/gopasspw/gopass/pkg/gopass/secrets"
)

// ErrUnknown is returned when the secret is not recognized.
// This is a sentinel error.
var ErrUnknown = fmt.Errorf("unknown secrets type")

// parseLegacyMIME is a fallback parser for the transient MIME format.
func parseLegacyMIME(buf []byte) (*secrets.AKV, error) {
	var hdr textproto.MIMEHeader

	body := &bytes.Buffer{}

	var pw string

	r := bufio.NewReader(bytes.NewReader(buf))

	line, err := r.ReadString('\n')
	if err != nil {
		return nil, fmt.Errorf("failed to read line: %w", err)
	}

	if strings.TrimSpace(line) != secrets.Ident {
		return nil, ErrUnknown
	}

	tpr := textproto.NewReader(r)
	hdr, err = tpr.ReadMIMEHeader()
	// we can reach EOF is there are no new line at the end of the secret file after the MIME header.
	if err != nil && !errors.Is(err, io.EOF) {
		// textproto.ProtocolError embeds the raw offending line, which may
		// contain secret data; replace it with a generic error message.
		var protoErr textproto.ProtocolError
		if errors.As(err, &protoErr) {
			return nil, &secrets.PermanentError{Err: errors.New("malformed MIME header")}
		}

		return nil, &secrets.PermanentError{Err: err}
	}

	if _, err := io.Copy(body, r); err != nil {
		return nil, &secrets.PermanentError{Err: err}
	}

	if pws := hdr.Values("Password"); len(pws) > 0 {
		pw = pws[0]
		hdr.Del("Password")
		if len(pws) > 1 {
			hdr["Password"] = pws[1:]
		}
	}

	if strings.ContainsAny(pw, "\r\n") || strings.TrimSpace(pw) == secrets.Ident || strings.TrimRight(pw, "\r\n") == "---" {
		return nil, &secrets.PermanentError{Err: fmt.Errorf("legacy MIME password cannot be safely converted")}
	}

	data := make(map[string][]string, len(hdr))
	for k := range hdr {
		lower := strings.ToLower(k)
		if strings.Contains(lower, ": ") || strings.ContainsAny(lower, "\r\n") {
			return nil, &secrets.PermanentError{Err: fmt.Errorf("legacy MIME header key cannot be safely converted")}
		}
		vals := hdr.Values(k)
		for _, v := range vals {
			if strings.ContainsAny(v, "\r\n") {
				return nil, &secrets.PermanentError{Err: fmt.Errorf("legacy MIME header value cannot be safely converted")}
			}
		}
		data[lower] = vals
	}

	return secrets.NewAKVWithData(pw, data, sanitizeLegacyMIMEBody(body.String()), true), nil
}

// sanitizeLegacyMIMEBody prevents body lines that look like a YAML document
// separator ("---") from reclassifying a converted AKV secret as YAML on the
// next Parse call.
func sanitizeLegacyMIMEBody(body string) string {
	if body == "" || !strings.Contains(body, "---") {
		return body
	}

	var sb strings.Builder
	sb.Grow(len(body) + 4)

	rem := body
	for rem != "" {
		var line string
		if idx := strings.IndexByte(rem, '\n'); idx >= 0 {
			line = rem[:idx+1]
			rem = rem[idx+1:]
		} else {
			line = rem
			rem = ""
		}

		if strings.TrimRight(line, "\r\n") == "---" {
			sb.WriteByte(' ')
		}
		sb.WriteString(line)
	}

	return sb.String()
}
