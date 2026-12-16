package dump

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMergeUnequalLengthsAndNumericMax(t *testing.T) {
	t.Parallel()

	td := t.TempDir()

	left := strings.Join([]string{
		"000000005AD76BD555C1D6D771DE417A4B87E4B4:9",
		"",
		"short",
		"00000000A8DAE4228F821FB418F59826079BF368:100",
		"00000000DD7F2A1C68A35673713783CA390C9E93:7",
	}, "\n")

	right := strings.Join([]string{
		"0000000011111111111111111111111111111111:1",
		"000000005AD76BD555C1D6D771DE417A4B87E4B4:100",
		"00000000A8DAE4228F821FB418F59826079BF368:9",
		"00000001E225B908BAC31C56DB04D892E47536E0:5",
		"00000008CD1806EB7B9B46A8F87690B2AC16F617:2",
	}, "\n")

	f1 := filepath.Join(td, "left.txt")
	f2 := filepath.Join(td, "right.txt")
	require.NoError(t, os.WriteFile(f1, []byte(left), 0o600))
	require.NoError(t, os.WriteFile(f2, []byte(right), 0o600))

	scanner, err := New(f1, f2)
	require.NoError(t, err)

	outPath := filepath.Join(td, "merged.txt.gz")
	require.NoError(t, scanner.Merge(t.Context(), outPath))

	if runtime.GOOS != "windows" {
		fi, err := os.Stat(outPath)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	}

	fh, err := os.Open(outPath)
	require.NoError(t, err)
	defer func() { _ = fh.Close() }()

	gzr, err := gzip.NewReader(fh)
	require.NoError(t, err)
	defer func() { _ = gzr.Close() }()

	raw, err := io.ReadAll(gzr)
	require.NoError(t, err)

	expected := strings.Join([]string{
		"0000000011111111111111111111111111111111:1",
		"000000005AD76BD555C1D6D771DE417A4B87E4B4:100",
		"00000000A8DAE4228F821FB418F59826079BF368:100",
		"00000000DD7F2A1C68A35673713783CA390C9E93:7",
		"00000001E225B908BAC31C56DB04D892E47536E0:5",
		"00000008CD1806EB7B9B46A8F87690B2AC16F617:2",
	}, "\n") + "\n"
	assert.Equal(t, expected, string(raw))

	// Refuses to overwrite a symlink.
	if runtime.GOOS != "windows" {
		target := filepath.Join(td, "victim.txt")
		require.NoError(t, os.WriteFile(target, []byte("keep"), 0o644))
		link := filepath.Join(td, "link.txt.gz")
		require.NoError(t, os.Symlink(target, link))

		require.Error(t, scanner.Merge(t.Context(), link))
		got, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "keep", string(got))
	}
}
