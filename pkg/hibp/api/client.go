// Package api implements an HIBP API client.
//
// Stability: best-effort stable. It is consumed by internal/audit and by the
// standalone gopass-hibp integration. Changes to its exported API follow the
// policy in docs/adr/A-12-pkg-api-stability.md.
package api

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

// URL is the HIBPv2 API URL.
var URL = "https://api.pwnedpasswords.com"

const (
	httpTimeout   = 30 * time.Second
	maxRangeBytes = 4 << 20 // 4 MiB
	maxRedirects  = 5
)

var (
	errRedirectBlocked  = errors.New("redirect blocked")
	errResponseTooLarge = errors.New("response body exceeds maximum allowed size")
	httpClient          = newHTTPClient(nil)
)

func newHTTPClient(baseTransport *http.Transport) *http.Client {
	var tr *http.Transport
	if baseTransport != nil {
		tr = baseTransport.Clone()
	} else if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = dt.Clone()
	} else {
		tr = &http.Transport{
			Proxy: http.ProxyFromEnvironment,
		}
	}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else if tr.TLSClientConfig.MinVersion < tls.VersionTLS12 {
		tr.TLSClientConfig.MinVersion = tls.VersionTLS12
	}

	return &http.Client{
		Timeout:   httpTimeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("%w: too many redirects", errRedirectBlocked)
			}
			orig := via[0].URL
			if req.URL.Scheme != orig.Scheme {
				return fmt.Errorf("%w: scheme change from %s to %s is not permitted", errRedirectBlocked, orig.Scheme, req.URL.Scheme)
			}
			if !strings.EqualFold(req.URL.Host, orig.Host) {
				return fmt.Errorf("%w: cross-host redirect to %s is not permitted", errRedirectBlocked, req.URL.Host)
			}

			return nil
		},
	}
}

func isValidSHA1Hex(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := range len(s) {
		if !isHexByte(s[i]) {
			return false
		}
	}

	return true
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'A' && c <= 'F') || (c >= 'a' && c <= 'f')
}

func fetchRange(ctx context.Context, client *http.Client, reqURL string) ([]byte, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, false, backoff.Permanent(err)
	}
	req.Header.Set("Add-Padding", "true")

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errRedirectBlocked) || ctx.Err() != nil {
			return nil, false, backoff.Permanent(err)
		}

		return nil, false, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}

	if resp.StatusCode >= http.StatusBadRequest && resp.StatusCode < http.StatusInternalServerError {
		return nil, false, backoff.Permanent(fmt.Errorf("HTTP request failed: %s", resp.Status))
	}

	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("HTTP request failed: %s", resp.Status)
	}

	body, err := readLimitedBody(resp.Body, maxRangeBytes)
	if err != nil {
		if errors.Is(err, errResponseTooLarge) {
			return nil, false, backoff.Permanent(err)
		}

		return nil, false, err
	}

	return body, true, nil
}

func readLimitedBody(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w (%d bytes)", errResponseTooLarge, limit)
	}

	return data, nil
}

// Lookup performs a lookup against the HIBP v2 API.
func Lookup(shaSum string) (uint64, error) {
	return LookupContext(context.Background(), shaSum)
}

// LookupContext performs a context-aware lookup against the HIBP v2 API.
func LookupContext(ctx context.Context, shaSum string) (uint64, error) {
	if !isValidSHA1Hex(shaSum) {
		return 0, fmt.Errorf("invalid shasum")
	}

	shaSum = strings.ToUpper(shaSum)
	prefix := shaSum[:5]
	suffix := shaSum[5:]

	var count uint64
	reqURL := fmt.Sprintf("%s/range/%s", URL, prefix)

	op := func() error {
		debug.Log("[%s] HTTP Request: %s", out.Secret(shaSum), reqURL)
		body, found, err := fetchRange(ctx, httpClient, reqURL)
		if err != nil || !found {
			return err
		}

		debug.Log("Body: %s", out.Secret(string(body)))
		for line := range strings.SplitSeq(string(body), "\n") {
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

	err := backoff.Retry(op, backoff.WithContext(bo, ctx))

	return count, err
}
