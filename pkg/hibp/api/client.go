// Package api implements an HIBP API client.
//
// Stability: best-effort stable. It is consumed by internal/audit and by the
// standalone gopass-hibp integration. Changes to its exported API follow the
// policy in docs/adr/A-12-pkg-api-stability.md.
package api

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/gopasspw/gopass/pkg/debug"
)

// URL is the HIBPv2 API URL.
var URL = "https://api.pwnedpasswords.com"

// requestTimeout bounds a single API request, including reading the response.
var requestTimeout = 30 * time.Second

// maxResponseSize is far above the size of a range response (about 40 KiB).
const maxResponseSize = 8 << 20

// fetch returns the response body for url. A 404 yields an empty body.
func fetch(url string) ([]byte, error) {
	client := &http.Client{Timeout: requestTimeout}

	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP request failed with status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil {
		return nil, err
	}

	if len(body) > maxResponseSize {
		return nil, fmt.Errorf("response exceeds %d bytes", maxResponseSize)
	}

	return body, nil
}

// Lookup performs a lookup against the HIBP v2 API.
func Lookup(shaSum string) (uint64, error) {
	if len(shaSum) != 40 {
		return 0, fmt.Errorf("invalid shasum")
	}

	shaSum = strings.ToUpper(shaSum)
	prefix := shaSum[:5]
	suffix := shaSum[5:]

	var count uint64
	url := fmt.Sprintf("%s/range/%s", URL, prefix)

	op := func() error {
		debug.Log("HTTP Request: %s", url)
		body, err := fetch(url)
		if err != nil {
			return err
		}

		debug.Log("Body: %s", string(body))
		for _, line := range strings.Split(string(body), "\n") {
			line = strings.TrimSpace(line)
			if len(line) < 37 {
				continue
			}
			if line[:35] != suffix {
				continue
			}
			if iv, err := strconv.ParseUint(line[36:], 10, 64); err == nil {
				count = iv

				return nil
			}
		}

		return nil
	}

	bo := backoff.NewExponentialBackOff()
	bo.MaxElapsedTime = 10 * time.Second

	err := backoff.Retry(op, bo)

	return count, err
}
