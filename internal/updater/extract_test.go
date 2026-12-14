//go:build !windows

package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractFile(t *testing.T) {
	// Create a temporary directory for testing
	tempDir := t.TempDir()
	dest := filepath.Join(tempDir, "gopass")

	// Create a sample gzip file
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	err := tw.WriteHeader(&tar.Header{
		Name: "gopass",
		Mode: 0o600,
		Size: int64(len("test content")),
	})
	require.NoError(t, err)
	_, err = tw.Write([]byte("test content"))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	err = extractFile(buf.Bytes(), "gopass.gz", dest)
	require.NoError(t, err)

	content, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, "test content", string(content))
}

func TestExtractToTempFile(t *testing.T) {
	// Create a temporary directory for testing
	tempDir := t.TempDir()
	dest := filepath.Join(tempDir, "gopass")

	// Create a sample gzip file
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	err := tw.WriteHeader(&tar.Header{
		Name: "gopass",
		Mode: 0o600,
		Size: int64(len("test content")),
	})
	require.NoError(t, err)
	_, err = tw.Write([]byte("test content"))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	tempFile, err := extractToTempFile(buf.Bytes(), "gopass.gz", dest, 0o750)
	require.NoError(t, err)
	defer func() { _ = os.Remove(tempFile) }()

	fi, err := os.Stat(tempFile)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o750), fi.Mode().Perm(), "permissions must be applied before rename")

	content, err := os.ReadFile(tempFile)
	require.NoError(t, err)
	assert.Equal(t, "test content", string(content))
}

func TestExtractToTempFileCleanupOnError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		filename string
		data     []byte
	}{
		{name: "invalid gzip", filename: "gopass.gz", data: []byte("not-gzip")},
		{name: "unsupported extension", filename: "gopass.rar", data: []byte("anything")},
		{name: "invalid zip", filename: "gopass.zip", data: []byte("not-zip")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			dest := filepath.Join(tempDir, "gopass")

			_, err := extractToTempFile(tc.data, tc.filename, dest, 0o755)
			require.Error(t, err)

			entries, err := os.ReadDir(tempDir)
			require.NoError(t, err)
			assert.Empty(t, entries, "temporary file must be cleaned up on extraction failure")
		})
	}
}

func TestExtractToTempFileArchiveTooLarge(t *testing.T) {
	tempDir := t.TempDir()
	dest := filepath.Join(tempDir, "gopass")

	oldMaxExtractSize := maxExtractSize
	maxExtractSize = 8
	t.Cleanup(func() {
		maxExtractSize = oldMaxExtractSize
	})

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	err := tw.WriteHeader(&tar.Header{
		Name: "gopass",
		Mode: 0o600,
		Size: int64(len("test content")),
	})
	require.NoError(t, err)
	_, err = tw.Write([]byte("test content"))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	_, err = extractToTempFile(buf.Bytes(), "gopass.gz", dest, 0o755)
	require.ErrorIs(t, err, errArchiveMemberTooBig)

	entries, err := os.ReadDir(tempDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "temporary file must be cleaned up when member exceeds limit")
}
