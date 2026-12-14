package dump

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testHibpSampleSorted = `000000005AD76BD555C1D6D771DE417A4B87E4B4
00000000A8DAE4228F821FB418F59826079BF368:42
00000000DD7F2A1C68A35673713783CA390C9E93:42
00000001E225B908BAC31C56DB04D892E47536E0:42
00000008CD1806EB7B9B46A8F87690B2AC16F617:42
0000000A0E3B9F25FF41DE4B5AC238C2D545C7A8:42
0000000A1D4B746FAA3FD526FF6D5BC8052FDB38:42
0000000CAEF405439D57847A8657218C618160B2:42
0000000FC1C08E6454BED24F463EA2129E254D43:42
00000010F4B38525354491E099EB1796278544B1`

const testHibpSampleUnsorted = `000000005AD76BD555C1D6D771DE417A4B87E4B4
00000000A8DAE4228F821FB418F59826079BF368:42
00000008CD1806EB7B9B46A8F87690B2AC16F617:42
0000000A0E3B9F25FF41DE4B5AC238C2D545C7A8:42
0000000A1D4B746FAA3FD526FF6D5BC8052FDB38:42
0000000CAEF405439D57847A8657218C618160B2:42
0000000FC1C08E6454BED24F463EA2129E254D43:42
00000000DD7F2A1C68A35673713783CA390C9E93:42
00000001E225B908BAC31C56DB04D892E47536E0:42
00000010F4B38525354491E099EB1796278544B1`

func Example() { //nolint:testableexamples
	ctx := context.Background()
	scanner, err := New("path/to/hibp-dump")
	if err != nil {
		panic(err)
	}
	matches := scanner.LookupBatch(ctx, []string{
		"list",
		"of",
		"sha1",
		"hashes",
	})
	fmt.Println(matches)
}

func TestScanner(t *testing.T) {
	t.Parallel()

	td := t.TempDir()

	ctx := t.Context()

	// no hibp dump, no scanner
	_, err := New()
	require.Error(t, err)

	// setup file and env (sorted)
	fn := filepath.Join(td, "dump.txt")
	require.NoError(t, os.WriteFile(fn, []byte(testHibpSampleSorted), 0o644))

	scanner, err := New(fn)
	require.NoError(t, err)
	assert.Equal(t, []string{}, scanner.LookupBatch(ctx, []string{"foobar"}))

	// setup file and env (unsorted)
	fn = filepath.Join(td, "dump.txt")
	require.NoError(t, os.WriteFile(fn, []byte(testHibpSampleUnsorted), 0o644))

	scanner, err = New(fn)
	require.NoError(t, err)
	assert.Equal(t, []string{}, scanner.LookupBatch(ctx, []string{"foobar"}))
	assert.Equal(t, []string(nil), scanner.LookupBatch(ctx, []string{}))

	// gzip
	fn = filepath.Join(td, "dump.txt.gz")
	require.NoError(t, testWriteGZ(fn, []byte(testHibpSampleSorted)))

	scanner, err = New(fn)
	require.NoError(t, err)
	assert.Equal(t, []string{}, scanner.LookupBatch(ctx, []string{"foobar"}))
}

func testWriteGZ(fn string, buf []byte) error {
	fh, err := os.OpenFile(fn, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}

	defer func() {
		_ = fh.Close()
	}()

	gzw := gzip.NewWriter(fh)
	defer func() {
		_ = gzw.Close()
	}()

	_, err = gzw.Write(buf)

	return err
}

func TestScannerSortedPositiveMatchesAndMixedCase(t *testing.T) {
	t.Parallel()

	td := t.TempDir()
	fn := filepath.Join(td, "sorted.txt")
	require.NoError(t, os.WriteFile(fn, []byte(testHibpSampleSorted), 0o600))

	scanner, err := New(fn)
	require.NoError(t, err)

	unpwnedBetween := "0000000090000000000000000000000000000000"
	pwned1 := "00000000A8DAE4228F821FB418F59826079BF368"
	pwned2 := "00000000DD7F2A1C68A35673713783CA390C9E93"
	pwnedLast := "00000010F4B38525354491E099EB1796278544B1"

	// Regression test for AUD-072: unpwned hash before pwned hash with :count suffix
	// previously caused scanSortedFile to skip pwned1 because line > in[i].
	matches := scanner.LookupBatch(t.Context(), []string{
		unpwnedBetween,
		pwned1,
		pwned2,
		pwnedLast,
	})
	slices.Sort(matches)
	assert.Equal(t, []string{pwned1, pwned2, pwnedLast}, matches)

	// Mixed-case inputs must be uppercased before sorting.
	mixedMatches := scanner.LookupBatch(t.Context(), []string{
		strings.ToLower(pwned1),
		pwned2,
		strings.ToLower(pwned1), // duplicate
		"not-a-valid-sha1",
	})
	slices.Sort(mixedMatches)
	assert.Equal(t, []string{pwned1, pwned2}, mixedMatches)
}

func TestScannerMalformedShortLinesNoPanic(t *testing.T) {
	t.Parallel()

	td := t.TempDir()
	pwned := "00000000A8DAE4228F821FB418F59826079BF368"

	sortedWithBlanks := "\nshort\n\n" + testHibpSampleSorted + "\n\nbadline\n"
	fnSorted := filepath.Join(td, "sorted-blanks.txt")
	require.NoError(t, os.WriteFile(fnSorted, []byte(sortedWithBlanks), 0o600))

	s1, err := New(fnSorted)
	require.NoError(t, err)
	assert.Equal(t, []string{pwned}, s1.LookupBatch(t.Context(), []string{pwned}))

	unsortedWithBlanks := "\nshort\n" + testHibpSampleUnsorted + "\nxxx\n"
	fnUnsorted := filepath.Join(td, "unsorted-blanks.txt")
	require.NoError(t, os.WriteFile(fnUnsorted, []byte(unsortedWithBlanks), 0o600))

	s2, err := New(fnUnsorted)
	require.NoError(t, err)
	assert.Equal(t, []string{pwned}, s2.LookupBatch(t.Context(), []string{pwned}))
}

func TestScannerGzipDecompressionLimitAndCancel(t *testing.T) {
	t.Parallel()

	td := t.TempDir()
	fn := filepath.Join(td, "bomb.txt.gz")

	var big bytes.Buffer
	for range 200 {
		big.WriteString("00000000A8DAE4228F821FB418F59826079BF368:42\n")
	}
	require.NoError(t, testWriteGZ(fn, big.Bytes()))

	scanner, err := New(fn)
	require.NoError(t, err)
	scanner.MaxDecompressedBytes = 256

	// Reading directly via open must fail with ErrDecompressedSizeExceeded.
	rdr, err := scanner.open(fn)
	require.NoError(t, err)
	buf := make([]byte, 1024)
	var readErr error
	for readErr == nil {
		_, readErr = rdr.Read(buf)
	}
	require.ErrorIs(t, readErr, ErrDecompressedSizeExceeded)
	require.NoError(t, rdr.Close())

	// Context cancellation must return cleanly without deadlocking.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_ = scanner.LookupBatch(ctx, []string{"00000000A8DAE4228F821FB418F59826079BF368"})
}
