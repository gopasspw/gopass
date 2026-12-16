package updater

import (
	"bytes"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useTestTLSServer configures httpClient and allowedHosts to trust the given
// httptest TLS server (enforcing TLS 1.3 and production checkRedirect) and
// restores globals on test cleanup.
func useTestTLSServer(t *testing.T, srv *httptest.Server) {
	t.Helper()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	origClient := httpClient
	origBaseURL := BaseURL
	origPreURL := PreReleaseBaseURL
	origHosts := make(map[string]bool, len(allowedHosts))
	for k, v := range allowedHosts {
		origHosts[k] = v
	}

	tr, ok := srv.Client().Transport.(*http.Transport)
	require.True(t, ok)
	cloned := tr.Clone()
	cloned.TLSClientConfig.MinVersion = tls.VersionTLS13

	allowedHosts[strings.ToLower(u.Hostname())] = true
	httpClient = &http.Client{
		Transport:     cloned,
		CheckRedirect: checkRedirect,
	}

	t.Cleanup(func() {
		httpClient = origClient
		BaseURL = origBaseURL
		PreReleaseBaseURL = origPreURL
		allowedHosts = origHosts
	})
}

func TestFetchLatestRelease(t *testing.T) {
	tests := []struct {
		name           string
		responseBody   string
		responseStatus int
		expectedError  bool
		expectedTag    string
	}{
		{
			name: "successful fetch",
			responseBody: `{
				"id": 1,
				"name": "v1.0.0",
				"tag_name": "v1.0.0",
				"draft": false,
				"prerelease": false,
				"published_at": "2021-01-01T00:00:00Z",
				"assets": []
			}`,
			responseStatus: http.StatusOK,
			expectedError:  false,
			expectedTag:    "v1.0.0",
		},
		{
			name:           "invalid status code",
			responseBody:   "",
			responseStatus: http.StatusInternalServerError,
			expectedError:  true,
		},
		{
			name: "invalid tag name",
			responseBody: `{
				"id": 1,
				"name": "1.0.0",
				"tag_name": "1.0.0",
				"draft": false,
				"prerelease": false,
				"published_at": "2021-01-01T00:00:00Z",
				"assets": []
			}`,
			responseStatus: http.StatusOK,
			expectedError:  true,
		},
		{
			name: "invalid JSON",
			responseBody: `{
				"id": 1,
				"name": "v1.0.0",
				"tag_name": "v1.0.0",
				"draft": false,
				"prerelease": false,
				"published_at": "2021-01-01T00:00:00Z",
				"assets": [`,
			responseStatus: http.StatusOK,
			expectedError:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.responseStatus)
				_, _ = w.Write([]byte(tt.responseBody))
			}))
			defer server.Close()

			useTestTLSServer(t, server)
			BaseURL = server.URL + "/repos/%s/%s/releases/latest"

			ctx := t.Context()
			release, err := FetchLatestRelease(ctx)

			if tt.expectedError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.expectedTag, release.TagName)
			}
		})
	}
}

func TestFetchLatestPrerelease(t *testing.T) {
	tests := []struct {
		name          string
		responseBody  string
		expectedError bool
		expectedTag   string
	}{
		{
			name: "picks highest, including prerelease",
			responseBody: `[
				{"id":1,"name":"v1.6.6","tag_name":"v1.6.6","draft":false,"prerelease":false,"published_at":"2021-01-01T00:00:00Z","assets":[]},
				{"id":2,"name":"v1.7.0-rc.1","tag_name":"v1.7.0-rc.1","draft":false,"prerelease":true,"published_at":"2021-01-02T00:00:00Z","assets":[]}
			]`,
			expectedTag: "v1.7.0-rc.1",
		},
		{
			name: "stable wins when higher",
			responseBody: `[
				{"id":1,"name":"v1.7.0","tag_name":"v1.7.0","draft":false,"prerelease":false,"published_at":"2021-01-03T00:00:00Z","assets":[]},
				{"id":2,"name":"v1.7.0-rc.1","tag_name":"v1.7.0-rc.1","draft":false,"prerelease":true,"published_at":"2021-01-02T00:00:00Z","assets":[]}
			]`,
			expectedTag: "v1.7.0",
		},
		{
			name: "ignores drafts and malformed tags",
			responseBody: `[
				{"id":1,"name":"v1.8.0","tag_name":"v1.8.0","draft":true,"prerelease":false,"published_at":"2021-01-04T00:00:00Z","assets":[]},
				{"id":2,"name":"invalid","tag_name":"1.0.0","draft":false,"prerelease":false,"published_at":"2021-01-02T00:00:00Z","assets":[]},
				{"id":3,"name":"v1.6.6","tag_name":"v1.6.6","draft":false,"prerelease":false,"published_at":"2021-01-01T00:00:00Z","assets":[]}
			]`,
			expectedTag: "v1.6.6",
		},
		{
			name:          "no usable release",
			responseBody:  `[]`,
			expectedError: true,
		},
		{
			name:          "invalid JSON",
			responseBody:  `[`,
			expectedError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tt.responseBody))
			}))
			defer server.Close()

			useTestTLSServer(t, server)
			PreReleaseBaseURL = server.URL + "/repos/%s/%s/releases"

			ctx := t.Context()
			release, err := FetchLatestPrerelease(ctx)

			if tt.expectedError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.expectedTag, release.TagName)
			}
		})
	}
}

func TestDownloadAsset(t *testing.T) {
	tests := []struct {
		name          string
		assets        []Asset
		wantAsset     string
		expectedError bool
		expectedName  string
	}{
		{
			name: "exact match download",
			assets: []Asset{
				{Name: "asset1.txt", URL: "/asset1.txt"},
				{Name: "asset2.txt", URL: "/asset2.txt"},
			},
			wantAsset:     "asset2.txt",
			expectedError: false,
			expectedName:  "asset2.txt",
		},
		{
			name: "suffix-only match rejected",
			assets: []Asset{
				{Name: "gopass_1.0.0_SHA256SUMS", URL: "/sums"},
			},
			wantAsset:     "SHA256SUMS",
			expectedError: true,
		},
		{
			name: "asset not found",
			assets: []Asset{
				{Name: "asset1.bin", URL: "/asset1.bin"},
			},
			wantAsset:     "asset1.txt",
			expectedError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("test content"))
			}))
			defer server.Close()

			useTestTLSServer(t, server)

			assets := make([]Asset, len(tt.assets))
			copy(assets, tt.assets)
			for i, a := range assets {
				assets[i].URL = server.URL + a.URL
			}

			name, _, err := downloadAsset(t.Context(), assets, tt.wantAsset, maxMetadataSize)

			if tt.expectedError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.expectedName, name)
			}
		})
	}
}

func TestDownloadSecurityGuards(t *testing.T) {
	t.Run("rejects plaintext http URL", func(t *testing.T) {
		plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("plaintext"))
		}))
		defer plainSrv.Close()

		_, err := tryDownload(t.Context(), plainSrv.URL+"/asset", maxMetadataSize)
		require.Error(t, err)
		assert.ErrorIs(t, err, errDisallowedURL)
	})

	t.Run("rejects redirect to http", func(t *testing.T) {
		plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("downgraded"))
		}))
		defer plainSrv.Close()

		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plainSrv.URL+"/downgraded", http.StatusFound)
		}))
		defer tlsSrv.Close()

		useTestTLSServer(t, tlsSrv)

		_, err := tryDownload(t.Context(), tlsSrv.URL+"/start", maxMetadataSize)
		require.Error(t, err)
		assert.ErrorIs(t, err, errDisallowedURL)
	})

	t.Run("rejects redirect to untrusted host", func(t *testing.T) {
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://untrusted.example.invalid/asset", http.StatusFound)
		}))
		defer tlsSrv.Close()

		useTestTLSServer(t, tlsSrv)

		_, err := tryDownload(t.Context(), tlsSrv.URL+"/start", maxMetadataSize)
		require.Error(t, err)
		assert.ErrorIs(t, err, errDisallowedURL)
	})

	t.Run("rejects excessive redirects", func(t *testing.T) {
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/loop", http.StatusFound)
		}))
		defer tlsSrv.Close()

		useTestTLSServer(t, tlsSrv)

		_, err := tryDownload(t.Context(), tlsSrv.URL+"/loop", maxMetadataSize)
		require.Error(t, err)
		assert.ErrorIs(t, err, errTooManyRedirects)
	})

	t.Run("rejects non-200 permanently on 404", func(t *testing.T) {
		var hits atomic.Int32
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.NotFound(w, r)
		}))
		defer tlsSrv.Close()

		useTestTLSServer(t, tlsSrv)

		_, err := tryDownload(t.Context(), tlsSrv.URL+"/missing", maxMetadataSize)
		require.Error(t, err)
		assert.Equal(t, int32(1), hits.Load(), "404 must not be retried")
	})

	t.Run("retries 500 then fails on timeout", func(t *testing.T) {
		var hits atomic.Int32
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer tlsSrv.Close()

		useTestTLSServer(t, tlsSrv)
		origTimeout := DownloadTimeout
		DownloadTimeout = 800 * time.Millisecond
		t.Cleanup(func() {
			DownloadTimeout = origTimeout
		})

		_, err := tryDownload(t.Context(), tlsSrv.URL+"/flaky", maxMetadataSize)
		require.Error(t, err)
		assert.GreaterOrEqual(t, hits.Load(), int32(2), "500 should be retried")
	})

	t.Run("rejects oversized download stream", func(t *testing.T) {
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Stream without Content-Length via chunked flushing.
			flusher, _ := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			chunk := bytes.Repeat([]byte("A"), 64)
			for range 10 {
				_, _ = w.Write(chunk)
				if flusher != nil {
					flusher.Flush()
				}
			}
		}))
		defer tlsSrv.Close()

		useTestTLSServer(t, tlsSrv)

		_, err := tryDownload(t.Context(), tlsSrv.URL+"/huge", 128)
		require.Error(t, err)
		assert.ErrorIs(t, err, errResponseTooLarge)
	})

	t.Run("rejects oversized API metadata response", func(t *testing.T) {
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("x"), 256))
		}))
		defer tlsSrv.Close()

		useTestTLSServer(t, tlsSrv)
		origLimit := maxMetadataSize
		maxMetadataSize = 64
		t.Cleanup(func() {
			maxMetadataSize = origLimit
		})

		_, err := get(t.Context(), tlsSrv.URL+"/repos/a/b/releases/latest")
		require.Error(t, err)
		assert.ErrorIs(t, err, errResponseTooLarge)
	})
}

type recordingSetter struct {
	values []int64
}

func (r *recordingSetter) Set(v int64) {
	r.values = append(r.values, v)
}

func TestPassThruCumulativeProgress(t *testing.T) {
	rec := &recordingSetter{}
	pt := &passThru{
		Reader: bytes.NewReader([]byte("abcdefghij")),
		Bar:    rec,
	}

	buf := make([]byte, 4)
	for {
		_, err := pt.Read(buf)
		if err != nil {
			break
		}
	}

	assert.Equal(t, []int64{4, 8, 10}, rec.values)
}
