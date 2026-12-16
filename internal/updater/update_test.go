//go:build !windows

package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

//nolint:wrapcheck
func TestIsUpdateable(t *testing.T) {
	ctx := config.NewContextInMemory()
	oldExec := executable

	defer func() {
		executable = oldExec
	}()

	td := t.TempDir()
	writableBin := filepath.Join(td, "gopass-writable")
	require.NoError(t, os.WriteFile(writableBin, []byte("bin"), 0o755))

	siblingDir := filepath.Join(td, "go-bin")
	require.NoError(t, os.MkdirAll(siblingDir, 0o755))
	siblingBin := filepath.Join(siblingDir, "gopass")
	require.NoError(t, os.WriteFile(siblingBin, []byte("bin"), 0o755))

	for _, tc := range []struct {
		name string
		pre  func() error
		exec func(context.Context) (string, error)
		post func() error
		ok   bool
	}{
		{
			name: "executable error",
			exec: func(context.Context) (string, error) {
				return "", fmt.Errorf("failed") //nolint:goerr113
			},
		},
		{
			name: "test binary",
			exec: func(context.Context) (string, error) {
				return "action.test", nil
			},
			ok: true,
		},
		{
			name: "force update",
			pre: func() error {
				t.Setenv("GOPASS_FORCE_UPDATE", "true")

				return nil
			},
			exec: func(context.Context) (string, error) {
				return "", nil
			},
			post: func() error {
				return os.Unsetenv("GOPASS_FORCE_UPDATE")
			},
			ok: true,
		},
		{
			name: "updateable with empty GOPATH",
			pre: func() error {
				t.Setenv("GOPATH", "")

				return nil
			},
			exec: func(context.Context) (string, error) {
				return writableBin, nil
			},
			ok: true,
		},
		{
			name: "updateable in GOPATH prefix-adjacent directory",
			pre: func() error {
				t.Setenv("GOPATH", filepath.Join(td, "go"))

				return nil
			},
			exec: func(context.Context) (string, error) {
				return siblingBin, nil
			},
			ok: true,
		},
		{
			name: "update in gopath",
			pre: func() error {
				t.Setenv("GOPATH", "/tmp/foo")

				return nil
			},
			exec: func(context.Context) (string, error) {
				return "/tmp/foo/gopass", nil
			},
		},
		{
			name: "stat error",
			pre: func() error {
				t.Setenv("GOPATH", "")

				return nil
			},
			exec: func(context.Context) (string, error) {
				return "/tmp/foo/gopass-does-not-exist", nil
			},
		},
		{
			name: "no regular file",
			pre: func() error {
				t.Setenv("GOPATH", "")

				return nil
			},
			exec: func(context.Context) (string, error) {
				return td, nil
			},
		},
		{
			name: "no write access to file",
			pre: func() error {
				t.Setenv("GOPATH", "")

				return os.WriteFile(filepath.Join(td, "gopass"), []byte("foobar"), 0o555)
			},
			exec: func(context.Context) (string, error) {
				return filepath.Join(td, "gopass"), nil
			},
		},
		{
			name: "no write access to dir",
			pre: func() error {
				t.Setenv("GOPATH", "")
				dir := filepath.Join(td, "bin")

				return os.Mkdir(dir, 0o555)
			},
			exec: func(context.Context) (string, error) {
				return filepath.Join(td, "bin"), nil
			},
		},
	} {
		if tc.pre != nil {
			require.NoError(t, tc.pre(), tc.name)
		}

		executable = tc.exec

		err := IsUpdateable(ctx)
		if tc.ok {
			require.NoError(t, err, tc.name)
		} else {
			require.Error(t, err, tc.name)
		}

		if tc.post != nil {
			require.NoError(t, tc.post(), tc.name)
		}
	}
}

func TestExpectedAssetNames(t *testing.T) {
	v := semver.MustParse("1.17.8")
	assert.Equal(t, "gopass_1.17.8_SHA256SUMS", expectedChecksumsName(v))
	assert.Equal(t, "gopass_1.17.8_SHA256SUMS.sig", expectedChecksumsSigName(v))
	assert.Equal(t, "gopass-1.17.8-linux-amd64.tar.gz", expectedArchiveName(v, "linux", "amd64", ""))
	assert.Equal(t, "gopass-1.17.8-windows-amd64.zip", expectedArchiveName(v, "windows", "amd64", ""))
	assert.Equal(t, "gopass-1.17.8-linux-armv6.tar.gz", expectedArchiveName(v, "linux", "arm", "6"))
	assert.Equal(t, "gopass-1.17.8-linux-armv7.tar.gz", expectedArchiveName(v, "linux", "arm", "7"))
	assert.Equal(t, "gopass-1.17.8-linux-armv7.tar.gz", expectedArchiveName(v, "linux", "arm", ""))
}

func makeTestTarGz(t *testing.T, payload string) []byte {
	t.Helper()

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name: "gopass",
		Mode: 0o755,
		Size: int64(len(payload)),
	}))
	_, err := tw.Write([]byte(payload))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	return buf.Bytes()
}

func makeTestSigningKey(t *testing.T) (*openpgp.Entity, []byte) {
	t.Helper()

	entity, err := openpgp.NewEntity("Test Release Key", "", "test@example.org", nil)
	require.NoError(t, err)

	var pubBuf bytes.Buffer
	w, err := armor.Encode(&pubBuf, openpgp.PublicKeyType, nil)
	require.NoError(t, err)
	require.NoError(t, entity.Serialize(w))
	require.NoError(t, w.Close())

	return entity, pubBuf.Bytes()
}

func signTestBytes(t *testing.T, entity *openpgp.Entity, data []byte) []byte {
	t.Helper()

	var sigBuf bytes.Buffer
	require.NoError(t, openpgp.ArmoredDetachSign(&sigBuf, entity, bytes.NewReader(data), nil))

	return sigBuf.Bytes()
}

func TestUpdateRejectsSignedVersionRollback(t *testing.T) {
	t.Setenv("GOPATH", "")
	t.Setenv("GOPASS_FORCE_UPDATE", "")

	entity, pubKey := makeTestSigningKey(t)
	origPubkeys := pubkeys
	pubkeys = [][]byte{pubKey}
	t.Cleanup(func() {
		pubkeys = origPubkeys
	})

	td := t.TempDir()
	binPath := filepath.Join(td, "gopass")
	require.NoError(t, os.WriteFile(binPath, []byte("current-v1.17.8"), 0o755))

	origExec := executable
	executable = func(context.Context) (string, error) { return binPath, nil }
	t.Cleanup(func() {
		executable = origExec
	})

	// Authentic signed v1.17.0 release artifacts.
	oldVer := semver.MustParse("1.17.0")
	oldArchiveName := expectedArchiveName(oldVer, runtime.GOOS, runtime.GOARCH, runtimeGOARM())
	oldArchive := makeTestTarGz(t, "vulnerable-v1.17.0")
	oldHash := sha256.Sum256(oldArchive)
	oldSums := fmt.Appendf(nil, "%x  %s\n", oldHash, oldArchiveName)
	oldSig := signTestBytes(t, entity, oldSums)

	t.Run("rejects replayed older asset names under newer tag", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/gopasspw/gopass/releases/latest":
				rel := Release{
					TagName: "v99.0.0",
					Assets: []Asset{
						{Name: expectedChecksumsName(oldVer), URL: srv.URL + "/sums"},
						{Name: expectedChecksumsSigName(oldVer), URL: srv.URL + "/sig"},
						{Name: oldArchiveName, URL: srv.URL + "/archive"},
					},
				}
				_ = json.NewEncoder(w).Encode(rel)
			case "/sums":
				_, _ = w.Write(oldSums)
			case "/sig":
				_, _ = w.Write(oldSig)
			case "/archive":
				_, _ = w.Write(oldArchive)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		useTestTLSServer(t, srv)
		BaseURL = srv.URL + "/repos/%s/%s/releases/latest"

		err := Update(config.NewContextInMemory(), semver.MustParse("1.17.8"), false)
		require.Error(t, err)

		got, readErr := os.ReadFile(binPath)
		require.NoError(t, readErr)
		assert.Equal(t, "current-v1.17.8", string(got))
	})

	t.Run("rejects renamed JSON assets pointing to older signed SHA256SUMS", func(t *testing.T) {
		newVer := semver.MustParse("99.0.0")
		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/gopasspw/gopass/releases/latest":
				rel := Release{
					TagName: "v99.0.0",
					Assets: []Asset{
						{Name: expectedChecksumsName(newVer), URL: srv.URL + "/sums"},
						{Name: expectedChecksumsSigName(newVer), URL: srv.URL + "/sig"},
						{Name: expectedArchiveName(newVer, runtime.GOOS, runtime.GOARCH, runtimeGOARM()), URL: srv.URL + "/archive"},
					},
				}
				_ = json.NewEncoder(w).Encode(rel)
			case "/sums":
				_, _ = w.Write(oldSums)
			case "/sig":
				_, _ = w.Write(oldSig)
			case "/archive":
				_, _ = w.Write(oldArchive)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		useTestTLSServer(t, srv)
		BaseURL = srv.URL + "/repos/%s/%s/releases/latest"

		err := Update(config.NewContextInMemory(), semver.MustParse("1.17.8"), false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")

		got, readErr := os.ReadFile(binPath)
		require.NoError(t, readErr)
		assert.Equal(t, "current-v1.17.8", string(got))
	})

	t.Run("accepts properly version-bound signed release", func(t *testing.T) {
		newVer := semver.MustParse("99.0.0")
		newArchiveName := expectedArchiveName(newVer, runtime.GOOS, runtime.GOARCH, runtimeGOARM())
		newArchive := makeTestTarGz(t, "patched-v99.0.0")
		newHash := sha256.Sum256(newArchive)
		newSums := fmt.Appendf(nil, "%x  %s\n", newHash, newArchiveName)
		newSig := signTestBytes(t, entity, newSums)

		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/gopasspw/gopass/releases/latest":
				rel := Release{
					TagName: "v99.0.0",
					Assets: []Asset{
						{Name: expectedChecksumsName(newVer), URL: srv.URL + "/sums"},
						{Name: expectedChecksumsSigName(newVer), URL: srv.URL + "/sig"},
						{Name: newArchiveName, URL: srv.URL + "/archive"},
					},
				}
				_ = json.NewEncoder(w).Encode(rel)
			case "/sums":
				_, _ = w.Write(newSums)
			case "/sig":
				_, _ = w.Write(newSig)
			case "/archive":
				_, _ = w.Write(newArchive)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		useTestTLSServer(t, srv)
		BaseURL = srv.URL + "/repos/%s/%s/releases/latest"

		err := Update(config.NewContextInMemory(), semver.MustParse("1.17.8"), false)
		require.NoError(t, err)

		got, readErr := os.ReadFile(binPath)
		require.NoError(t, readErr)
		assert.Equal(t, "patched-v99.0.0", string(got))
	})
}
