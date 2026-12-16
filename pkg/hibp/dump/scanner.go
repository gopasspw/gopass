// Package dump implements an haveibeenpwned.com dump scanner. It is designed
// to operate on HIBP SHA-1 dumps which are ordered by hash. It will work with
// dumps ordered by prevalence, too. But processing those will take much, much
// longer.
//
// The HIBP dumps are not available for download anymore. This package is kept
// for users that still have local dumps around (possibly manually curated).
// Consider using the "download" command and the online API instead.
//
// Unfortunately these dumps need to be unpacked before use. Only plain text
// and gzip compressed dumps are supported. Use 7z to extract the dumps and
// (re-)compress them with gzip if necessary.
//
// Stability: best-effort stable. It is consumed by internal/audit and by the
// standalone gopass-hibp integration. Changes to its exported API follow the
// policy in docs/adr/A-12-pkg-api-stability.md.
package dump

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
)

// MaxDecompressedBytes is the default maximum number of uncompressed bytes
// read from a gzip-compressed HIBP dump file (64 GiB).
var MaxDecompressedBytes int64 = 64 << 30

// ErrDecompressedSizeExceeded is returned when a gzip-compressed dump exceeds
// the configured decompression size cap.
var ErrDecompressedSizeExceeded = errors.New("gzip dump exceeds maximum decompressed size")

// Scanner is a HIBP dump scanner.
type Scanner struct {
	dumps                []string
	MaxDecompressedBytes int64
}

func (s *Scanner) maxDecompressedBytes() int64 {
	if s != nil && s.MaxDecompressedBytes > 0 {
		return s.MaxDecompressedBytes
	}

	return MaxDecompressedBytes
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

// New creates a new scanner. Provide a list of filenames to HIBP SHA-1 dumps.
// Those should be ordered by hash or lookups will take forever.
func New(dumps ...string) (*Scanner, error) {
	ok := make([]string, 0, len(dumps))
	for _, dump := range dumps {
		if !fsutil.IsFile(dump) {
			continue
		}
		ok = append(ok, dump)
	}
	if len(ok) < 1 {
		return nil, fmt.Errorf("no valid dumps given")
	}

	return &Scanner{
		dumps: ok,
	}, nil
}

// LookupBatch takes a slice SHA1 hashes and matches them against
// the provided dumps.
func (s *Scanner) LookupBatch(ctx context.Context, in []string) []string {
	if len(in) < 1 {
		return nil
	}

	normalized := make([]string, 0, len(in))
	for _, hash := range in {
		h := strings.ToUpper(strings.TrimSpace(hash))
		if !isValidSHA1Hex(h) {
			continue
		}
		normalized = append(normalized, h)
	}
	if len(normalized) < 1 {
		return []string{}
	}

	slices.Sort(normalized)
	normalized = slices.Compact(normalized)

	out := make([]string, 0, len(normalized))
	results := make(chan string, len(normalized))
	done := make(chan struct{}, len(s.dumps))

	for _, fn := range s.dumps {
		go s.scanFile(ctx, fn, normalized, results, done)
	}

	go func() {
		for result := range results {
			out = append(out, result)
		}
		done <- struct{}{}
	}()

	for range s.dumps {
		<-done
	}
	close(results)
	<-done

	return out
}

func (s *Scanner) scanFile(ctx context.Context, fn string, in []string, results chan string, done chan struct{}) {
	defer func() {
		done <- struct{}{}
	}()

	if s.isSorted(fn) {
		debug.Log("file %s appears to be sorted", fn)
		s.scanSortedFile(ctx, fn, in, results)

		return
	}
	debug.Log("file %s is not sorted", fn)
	s.scanUnsortedFile(ctx, fn, in, results)
}

// open opens the given dump file for reading. gzip compressed dumps are
// transparently decompressed with an upper bound on decompressed bytes.
func (s *Scanner) open(fn string) (io.ReadCloser, error) {
	fh, err := os.Open(fn)
	if err != nil {
		return nil, err
	}

	if !strings.HasSuffix(fn, ".gz") {
		return fh, nil
	}

	gzr, err := gzip.NewReader(fh)
	if err != nil {
		_ = fh.Close()

		return nil, err
	}

	rdr := &limitedDecompressReader{
		r:     gzr,
		limit: s.maxDecompressedBytes(),
	}

	return &readCloser{Reader: rdr, closers: []io.Closer{gzr, fh}}, nil
}

type limitedDecompressReader struct {
	r     io.Reader
	limit int64
	read  int64
}

func (l *limitedDecompressReader) Read(p []byte) (int, error) {
	if l.limit <= 0 {
		return l.r.Read(p)
	}
	if l.read >= l.limit {
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			return 0, fmt.Errorf("%w (%d bytes)", ErrDecompressedSizeExceeded, l.limit)
		}
		if err != nil {
			return 0, err
		}

		return 0, io.EOF
	}
	rem := l.limit - l.read
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := l.r.Read(p)
	l.read += int64(n)

	return n, err
}

type readCloser struct {
	io.Reader
	closers []io.Closer
}

func (rc *readCloser) Close() error {
	var errs []error
	for _, c := range rc.closers {
		if err := c.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

func (s *Scanner) isSorted(fn string) bool {
	rdr, err := s.open(fn)
	if err != nil {
		return false
	}
	defer func() {
		_ = rdr.Close()
	}()

	lineNo := 0
	lastLine := ""
	scanner := bufio.NewScanner(rdr)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if len(line) < 40 {
			continue
		}

		lineNo++
		if lineNo > 100 {
			return true
		}

		hash := strings.ToUpper(line[:40])
		if hash < lastLine {
			return false
		}
		lastLine = hash
	}

	if scanner.Err() != nil {
		debug.Log("Failed to scan file %s: %s", fn, scanner.Err())

		return false
	}

	return true
}

func (s *Scanner) scanSortedFile(ctx context.Context, fn string, in []string, results chan string) {
	rdr, err := s.open(fn)
	if err != nil {
		debug.Log("Failed to open file %s: %s", fn, err)

		return
	}
	defer func() {
		_ = rdr.Close()
	}()

	debug.Log("Checking file %s ...\n", fn)

	// index in input (sorted SHA sums)
	i := 0
	lineNo := 0
	numMatches := 0
	scanner := bufio.NewScanner(rdr)
SCAN:
	for scanner.Scan() {
		// check for context cancelation
		select {
		case <-ctx.Done():
			break SCAN
		default:
		}

		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if len(line) < 40 {
			continue
		}

		if in == nil {
			select {
			case results <- line:
			case <-ctx.Done():
				break SCAN
			}

			continue
		}

		if i >= len(in) {
			break
		}

		hash := strings.ToUpper(line[:40])

		// advance in sha sums from store until we've reached the position in
		// the file, comparing only the 40-char hash (never the :count suffix).
		for i < len(in) && hash > in[i] {
			i++
		}
		if i >= len(in) {
			break
		}

		if hash == in[i] {
			select {
			case results <- hash:
			case <-ctx.Done():
				break SCAN
			}
			debug.Log("[%s] MATCH at line %d: %s", fn, lineNo, out.Secret(hash))
			numMatches++
			// advance to next sha sum from store and next line in file
			i++
		}
	}

	if scanner.Err() != nil {
		debug.Log("Failed to scan file %s: %s", fn, scanner.Err())
	}

	debug.Log("Finished checking file %s (%d matches)", fn, numMatches)
}

func (s *Scanner) scanUnsortedFile(ctx context.Context, fn string, in []string, results chan string) {
	rdr, err := s.open(fn)
	if err != nil {
		debug.Log("Failed to open file %s: %s", fn, err)

		return
	}
	defer func() {
		_ = rdr.Close()
	}()

	lines := make(chan string, 1024)
	worker := runtime.NumCPU()
	done := make(chan struct{}, worker)
	for i := range worker {
		debug.Log("[%d] Starting matcher ...", i)
		go s.matcher(ctx, in, lines, results, done)
	}

	debug.Log("Checking file %s ...\n", fn)
	scanner := bufio.NewScanner(rdr)
SCAN:
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			break SCAN
		case lines <- scanner.Text():
		}
	}
	close(lines)

	for range worker {
		<-done
	}

	if scanner.Err() != nil {
		debug.Log("Failed to scan file %s: %s", fn, scanner.Err())
	}

	debug.Log("Finished checking file %s", fn)
}

func (s *Scanner) matcher(ctx context.Context, in []string, lines chan string, results chan string, done chan struct{}) {
	defer func() {
		done <- struct{}{}
	}()

LINE:
	for line := range lines {
		// check for context cancelation
		select {
		case <-ctx.Done():
			break LINE
		default:
		}

		line = strings.ToUpper(strings.TrimSpace(line))
		if len(line) < 40 {
			continue LINE
		}
		hash := line[:40]
		if _, found := slices.BinarySearch(in, hash); found {
			select {
			case results <- hash:
			case <-ctx.Done():
				break LINE
			}
		}
	}
}
