package api

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/termio"
)

var (
	// numChunks is the number of 5-hex-digit HIBP prefixes (16^5 = 1,048,576).
	// Overridable in tests.
	numChunks = 1024 * 1024

	// maxChunkBytes bounds uncompressed bytes copied from a single chunk file.
	// Overridable in tests.
	maxChunkBytes int64 = 16 << 20 // 16 MiB

	errChunkTooLarge = errors.New("chunk exceeds maximum decompressed size")
)

// Download will download the list of all hashes from the API to a single, gzipped txt file.
// This is inspired by the "official" .NET based download tool. It does exactly 16⁵ / 1024*1024 (1M) requests
// to fetch all the possible prefixes.
func Download(ctx context.Context, path string, keep bool) error {
	if path == "" {
		return fmt.Errorf("need output path")
	}
	if fsutil.IsDir(path) {
		path = filepath.Join(path, fmt.Sprintf("pwned-passwords-sha1-ordered-by-hash-%s.txt.gz", time.Now().Format("2006-01-02")))
	}
	if !strings.HasSuffix(path, ".gz") {
		path += ".gz"
	}

	if err := rejectSymlink(path); err != nil {
		return err
	}

	dir := filepath.Join(filepath.Dir(path), ".hibp-dl")
	if err := prepareDir(dir); err != nil {
		return err
	}

	fmt.Printf("Downloading hashes to %s ...", dir)

	maxVal := numChunks
	bar := termio.NewProgressBar(int64(maxVal))
	bar.Hidden = ctxutil.IsHidden(ctx)

	dlCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	numWorkers := max(runtime.NumCPU()*4, 1)
	jobs := make(chan int, numWorkers*2)

	var (
		wg       sync.WaitGroup
		errOnce  sync.Once
		firstErr error
	)
	recordErr := func(err error) {
		errOnce.Do(func() {
			firstErr = err
			cancel()
		})
	}

	for range numWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()

			for chunk := range jobs {
				if dlCtx.Err() != nil {
					return
				}
				if err := downloadChunk(dlCtx, chunk, dir, keep); err != nil {
					recordErr(fmt.Errorf("chunk %05X failed: %w", chunk, err))

					return
				}
				bar.Inc()
			}
		}()
	}

FEED:
	for i := range maxVal {
		select {
		case <-dlCtx.Done():
			break FEED
		case jobs <- i:
		}
	}
	close(jobs)
	wg.Wait()
	bar.Done()

	if firstErr != nil {
		return firstErr
	}

	if ctx.Err() != nil {
		return fmt.Errorf("user aborted: %w", ctx.Err())
	}

	fmt.Println("Download done.")

	fmt.Println("Assembling chunks ...")

	if err := joinChunks(dir, path, keep); err != nil {
		return err
	}

	fmt.Printf("Chunks assembled at %s\n", path)

	return nil
}

func rejectSymlink(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}

		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to follow symlink %s", path)
	}

	return nil
}

// prepareDir creates the chunk directory for the user only. It accepts an
// existing one, so a download can resume, if only the user can write to it.
func prepareDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}

	err := os.Mkdir(dir, 0o700)
	if err == nil {
		return nil
	}

	if !errors.Is(err, fs.ErrExist) {
		return err
	}

	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}

	if !fi.IsDir() {
		return fmt.Errorf("not a directory")
	}

	return writableByUserOnly(fi)
}

func joinChunks(dir, path string, keep bool) error {
	if err := rejectSymlink(path); err != nil {
		return err
	}

	dirs, err := os.ReadDir(dir)
	if err != nil {
		return err
	}

	fh, err := os.CreateTemp(filepath.Dir(path), ".hibp-join-*.gz.tmp")
	if err != nil {
		return err
	}
	tmpName := fh.Name()
	committed := false
	defer func() {
		if !committed {
			_ = fh.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if err := fh.Chmod(0o600); err != nil {
		return err
	}

	gzw := gzip.NewWriter(fh)

	bar := termio.NewProgressBar(int64(len(dirs)))

	for _, de := range dirs {
		// XXXXX.gz
		if len(de.Name()) != 8 {
			continue
		}
		if strings.HasPrefix(de.Name(), ".") {
			continue
		}
		if !strings.HasSuffix(de.Name(), ".gz") {
			continue
		}
		if err := copyChunk(gzw, filepath.Join(dir, de.Name())); err != nil {
			bar.Done()

			return err
		}

		bar.Inc()
	}
	bar.Done()

	if err := gzw.Close(); err != nil {
		return err
	}
	if err := fh.Sync(); err != nil {
		return err
	}
	if err := fh.Close(); err != nil {
		return err
	}

	if err := rejectSymlink(path); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	committed = true

	if keep {
		return nil
	}

	return os.RemoveAll(dir)
}

func copyChunk(w io.Writer, fn string) error {
	if err := rejectSymlink(fn); err != nil {
		return err
	}

	fh, err := os.Open(fn)
	if err != nil {
		return err
	}
	defer func() {
		_ = fh.Close()
	}()

	gzr, err := gzip.NewReader(fh)
	if err != nil {
		return err
	}

	limit := maxChunkBytes
	n, err := io.Copy(w, io.LimitReader(gzr, limit+1))
	if err != nil {
		_ = gzr.Close()

		return err
	}
	if n > limit {
		_ = gzr.Close()

		return fmt.Errorf("%w (%s > %d bytes)", errChunkTooLarge, filepath.Base(fn), limit)
	}
	if err := gzr.Close(); err != nil {
		return err
	}

	debug.Log("Copied %d bytes from %s", n, fn)

	return nil
}

func downloadChunk(ctx context.Context, chunk int, dir string, keep bool) error {
	prefix := fmt.Sprintf("%05X", chunk)

	fn := filepath.Join(dir, prefix+".gz")
	if err := rejectSymlink(fn); err != nil {
		return err
	}
	if keep && fsutil.IsFile(fn) {
		debug.Log("re-using existing file for chunk #%d: %s", chunk, fn)

		return nil
	}

	reqURL := URL + "/range/" + prefix

	var body []byte
	var found bool
	op := func() error {
		debug.Log("HTTP Request: %s", reqURL)
		var err error
		body, found, err = fetchRange(ctx, httpClient, reqURL)

		return err
	}

	bo := backoff.NewExponentialBackOff()
	bo.MaxElapsedTime = 10 * time.Second

	if err := backoff.Retry(op, backoff.WithContext(bo, ctx)); err != nil {
		return err
	}

	fh, err := os.CreateTemp(dir, prefix+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := fh.Name()
	committed := false
	defer func() {
		if !committed {
			_ = fh.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if err := fh.Chmod(0o600); err != nil {
		return err
	}

	gzw := gzip.NewWriter(fh)
	if found {
		for line := range strings.SplitSeq(string(body), "\n") {
			line = strings.TrimSpace(line)
			if len(line) < 37 {
				continue
			}
			if _, err := fmt.Fprintf(gzw, "%s%s\n", prefix, line); err != nil {
				return err
			}
		}
	}

	if err := gzw.Close(); err != nil {
		return err
	}
	if err := fh.Sync(); err != nil {
		return err
	}
	if err := fh.Close(); err != nil {
		return err
	}

	if err := rejectSymlink(fn); err != nil {
		return err
	}
	if err := os.Rename(tmpName, fn); err != nil {
		return err
	}
	committed = true

	return nil
}
