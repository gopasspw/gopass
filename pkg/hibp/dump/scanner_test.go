package dump

import (
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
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

func TestScannerShortLines(t *testing.T) {
	t.Parallel()

	const hash = "00000008CD1806EB7B9B46A8F87690B2AC16F617"

	for _, tc := range []struct {
		name string
		dump string
	}{
		{
			name: "sorted",
			dump: "\n0000\n" + testHibpSampleSorted + "\n",
		},
		{
			name: "unsorted",
			dump: testHibpSampleUnsorted + "\n\n0000\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fn := filepath.Join(t.TempDir(), "dump.txt")
			require.NoError(t, os.WriteFile(fn, []byte(tc.dump), 0o644))

			scanner, err := New(fn)
			require.NoError(t, err)
			assert.Equal(t, []string{hash}, scanner.LookupBatch(t.Context(), []string{hash}))
		})
	}
}
