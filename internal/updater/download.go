package updater

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/termio"
)

var (
	// DownloadTimeout is the overall timeout for the download, including all retries.
	DownloadTimeout = time.Minute * 5

	// maxMetadataSize caps API JSON, checksum, and signature responses.
	maxMetadataSize int64 = 10 << 20 // 10 MiB

	// maxArchiveSize caps release archive downloads.
	maxArchiveSize int64 = 100 << 20 // 100 MiB

	maxRedirects = 5

	allowedHosts = map[string]bool{
		"github.com":                           true,
		"api.github.com":                       true,
		"objects.githubusercontent.com":        true,
		"release-assets.githubusercontent.com": true,
	}

	errDisallowedURL    = errors.New("disallowed update URL")
	errTooManyRedirects = errors.New("too many redirects")
	errResponseTooLarge = errors.New("response body exceeds size limit")

	httpClient = newHTTPClient()
)

func newHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				// enforce TLS 1.3
				MinVersion: tls.VersionTLS13,
			},
			Proxy: http.ProxyFromEnvironment,
		},
		CheckRedirect: checkRedirect,
	}
}

func validateURL(u *url.URL) error {
	if u == nil {
		return fmt.Errorf("%w: nil URL", errDisallowedURL)
	}

	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("%w: scheme %q is not https", errDisallowedURL, u.Scheme)
	}

	if u.User != nil {
		return fmt.Errorf("%w: URL must not contain userinfo", errDisallowedURL)
	}

	host := strings.ToLower(u.Hostname())
	if !allowedHosts[host] {
		return fmt.Errorf("%w: host %q is not allowed", errDisallowedURL, host)
	}

	return nil
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("%w: stopped after %d redirects", errTooManyRedirects, maxRedirects)
	}

	return validateURL(req.URL)
}

func tryDownload(ctx context.Context, rawURL string, maxSize int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, DownloadTimeout)
	defer cancel()

	bo := backoff.NewExponentialBackOff()
	bo.MaxElapsedTime = DownloadTimeout

	var buf []byte

	//nolint:wrapcheck
	return buf, backoff.Retry(func() error {
		select {
		case <-ctx.Done():
			return backoff.Permanent(fmt.Errorf("user aborted"))
		default:
		}
		d, err := download(ctx, rawURL, maxSize)
		if err == nil {
			buf = d
		}

		return err
	}, bo)
}

func download(ctx context.Context, rawURL string, maxSize int64) ([]byte, error) {
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return nil, backoff.Permanent(fmt.Errorf("invalid URL %q: %w", rawURL, err))
	}

	if err := validateURL(parsedURL); err != nil {
		return nil, backoff.Permanent(err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return nil, backoff.Permanent(fmt.Errorf("failed to create request: %w", err))
	}

	// we want binary data, please
	req.Header.Set("Accept", "application/octet-stream")

	t0 := time.Now()

	resp, err := httpClient.Do(req)
	if err != nil {
		if errors.Is(err, errDisallowedURL) || errors.Is(err, errTooManyRedirects) {
			return nil, backoff.Permanent(fmt.Errorf("failed to download %s: %w", rawURL, err))
		}

		return nil, fmt.Errorf("failed to download %s: %w", rawURL, err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK {
		statusErr := fmt.Errorf("unexpected HTTP status %d (%s) downloading %s", resp.StatusCode, resp.Status, rawURL)
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError {
			return nil, statusErr
		}

		return nil, backoff.Permanent(statusErr)
	}

	if maxSize > 0 && resp.ContentLength > maxSize {
		return nil, backoff.Permanent(fmt.Errorf("%w: content length %d exceeds %d bytes", errResponseTooLarge, resp.ContentLength, maxSize))
	}

	// do not show progress bar for small assets, like SHA256SUMS
	total := max(resp.ContentLength, 0)
	bar := termio.NewProgressBar(total)
	bar.Hidden = ctxutil.IsHidden(ctx) || resp.ContentLength < 10000

	var rd io.Reader = resp.Body
	if maxSize > 0 {
		rd = io.LimitReader(resp.Body, maxSize+1)
	}

	body := &passThru{
		Reader: rd,
		Bar:    bar,
	}

	buf := &bytes.Buffer{}

	count, err := io.Copy(buf, body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	if maxSize > 0 && count > maxSize {
		return nil, backoff.Permanent(fmt.Errorf("%w: response exceeds %d bytes", errResponseTooLarge, maxSize))
	}

	bar.Set(count)
	bar.Done()

	elapsed := time.Since(t0)
	debug.Log("Transferred %d bytes from %q in %s", count, rawURL, elapsed)

	return buf.Bytes(), nil
}

type setter interface {
	Set(int64)
}

type passThru struct {
	io.Reader
	Bar   setter
	total int64
}

func (pt *passThru) Read(p []byte) (int, error) {
	n, err := pt.Reader.Read(p)
	if n > 0 {
		pt.total += int64(n)
		if pt.Bar != nil {
			pt.Bar.Set(pt.total)
		}
	}

	return n, err //nolint:wrapcheck
}
