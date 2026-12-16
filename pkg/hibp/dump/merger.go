package dump

import (
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

func (s *Scanner) Merge(ctx context.Context, outfile string) error {
	if len(s.dumps) != 2 {
		return fmt.Errorf("nothing to merge")
	}
	for _, dump := range s.dumps {
		if !s.isSorted(dump) {
			return fmt.Errorf("merging unsorted input files is not supported")
		}
	}
	if !strings.HasSuffix(outfile, ".gz") {
		outfile += ".gz"
	}

	if fi, err := os.Lstat(outfile); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to overwrite symlink %s", outfile)
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	fmt.Printf("Merging %+v into %s\n", s.dumps, outfile)

	fh, err := os.CreateTemp(filepath.Dir(outfile), ".hibp-merge-*.gz.tmp")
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

	mergeCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	resLeft := make(chan string, 1024)
	resRight := make(chan string, 1024)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.scanSortedFile(mergeCtx, s.dumps[0], nil, resLeft)
		close(resLeft)
	}()
	go func() {
		defer wg.Done()
		s.scanSortedFile(mergeCtx, s.dumps[1], nil, resRight)
		close(resRight)
	}()

	mergeErr := mergeStreams(gzw, resLeft, resRight)
	if mergeErr != nil {
		cancel()
	}
	wg.Wait()
	if mergeErr != nil {
		return mergeErr
	}
	if err := ctx.Err(); err != nil {
		return err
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

	if fi, err := os.Lstat(outfile); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to overwrite symlink %s", outfile)
	}

	if err := os.Rename(tmpName, outfile); err != nil {
		return err
	}
	committed = true

	return nil
}

type mergeEntry struct {
	line     string
	hash     string
	count    uint64
	hasCount bool
}

func nextMergeEntry(ch <-chan string) (mergeEntry, bool) {
	for line := range ch {
		line = strings.TrimSpace(line)
		if len(line) < 40 {
			continue
		}
		hash := strings.ToUpper(line[:40])
		if !isValidSHA1Hex(hash) {
			continue
		}
		entry := mergeEntry{
			line: hash,
			hash: hash,
		}
		if len(line) > 40 && line[40] == ':' {
			cnt, err := strconv.ParseUint(line[41:], 10, 64)
			if err == nil {
				entry.count = cnt
				entry.hasCount = true
				entry.line = fmt.Sprintf("%s:%d", hash, cnt)
			}
		}

		return entry, true
	}

	return mergeEntry{}, false
}

func mergeStreams(gzw *gzip.Writer, resLeft, resRight <-chan string) error {
	left, lok := nextMergeEntry(resLeft)
	right, rok := nextMergeEntry(resRight)

	for lok || rok {
		switch {
		case lok && (!rok || left.hash < right.hash):
			if _, err := fmt.Fprintln(gzw, left.line); err != nil {
				return err
			}
			left, lok = nextMergeEntry(resLeft)
		case rok && (!lok || right.hash < left.hash):
			if _, err := fmt.Fprintln(gzw, right.line); err != nil {
				return err
			}
			right, rok = nextMergeEntry(resRight)
		default:
			if left.hasCount || right.hasCount {
				maxVal := max(left.count, right.count)
				if _, err := fmt.Fprintf(gzw, "%s:%d\n", left.hash, maxVal); err != nil {
					return err
				}
			} else {
				if _, err := fmt.Fprintln(gzw, left.hash); err != nil {
					return err
				}
			}
			left, lok = nextMergeEntry(resLeft)
			right, rok = nextMergeEntry(resRight)
		}
	}

	return nil
}
