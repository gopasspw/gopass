package tests

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/gopasspw/gopass/internal/audit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAudit(t *testing.T) {
	ts := newTester(t)
	defer ts.teardown()

	ts.initStore()
	ts.initSecrets("")

	t.Run("audit the test store", func(t *testing.T) {
		out, err := ts.run("audit")
		require.Error(t, err)
		assert.Contains(t, out, "crunchy")
	})
}

func TestAuditTokenExpiry(t *testing.T) {
	ts := newTester(t)
	defer ts.teardown()
	ts.initStore()

	const name = "services/api-token"
	const oldToken = "ExpiredSyntheticToken!123456789"
	const newToken = "RenewedSyntheticToken!987654321"
	content := oldToken + "\nexpire: 2000-01-01\nissuer: example\n"
	_, err := ts.runCmd([]string{ts.Binary, "insert", name}, []byte(content))
	require.NoError(t, err)
	reportFile := filepath.Join(ts.tempDir, "expiry.json")
	runAudit := func() audit.Finding {
		t.Helper()
		output, err := ts.runCmd([]string{ts.Binary, "audit", "--expiry-days", "30", "--format", "json", "--output-file", reportFile}, nil)
		require.NoError(t, err, output)
		data, err := os.ReadFile(reportFile)
		require.NoError(t, err)
		assert.NotContains(t, string(data), oldToken)
		assert.NotContains(t, string(data), newToken)
		var report struct {
			Secrets map[string]audit.SecretReport `json:"secrets"`
		}
		require.NoError(t, json.Unmarshal(data, &report))
		require.Len(t, report.Secrets, 1)

		return report.Secrets[name].Findings["expiry"]
	}
	assert.Equal(t, "warning", runAudit().Severity)

	replacement := newToken + "\nexpire: 2000-01-01\nissuer: example\n"
	_, err = ts.runCmd([]string{ts.Binary, "insert", "--force", name}, []byte(replacement))
	require.NoError(t, err)
	output, err := ts.run("show -o " + name)
	require.NoError(t, err)
	assert.Equal(t, newToken, output)
	output, err = ts.run("show " + name + " expire")
	require.NoError(t, err)
	assert.Equal(t, "2000-01-01", output)
	assert.Equal(t, "warning", runAudit().Severity)
	_, err = ts.runCmd([]string{ts.Binary, "insert", "--force", name, "expire"}, []byte("2099-01-01"))
	require.NoError(t, err)
	assert.Equal(t, "none", runAudit().Severity)
	output, err = ts.run("show " + name + " issuer")
	require.NoError(t, err)
	assert.Equal(t, "example", output)
}
