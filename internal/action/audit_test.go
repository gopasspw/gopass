package action

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/audit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAudit(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithHidden(ctx, true)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	stdout = buf
	defer func() {
		out.Stdout = os.Stdout
		stdout = os.Stdout
	}()

	t.Run("expect audit to complains on very weak passwords", func(t *testing.T) {
		sec := secrets.NewAKV()
		sec.SetPassword("123")
		require.NoError(t, act.Store.Set(ctx, "bar", sec))
		require.NoError(t, act.Store.Set(ctx, "baz", sec))

		require.Error(t, act.Audit(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"full": "true"})), buf.String())
		buf.Reset()
	})

	t.Run("test with filter", func(t *testing.T) {
		c := gptest.CliCtx(ctx, t, "foo")
		require.Error(t, act.Audit(ctx, c))
		buf.Reset()
	})

	t.Run("test empty store", func(t *testing.T) {
		for _, v := range []string{"foo", "bar", "baz"} {
			require.NoError(t, act.Store.Delete(ctx, v))
		}
		require.NoError(t, act.Audit(ctx, gptest.CliCtx(ctx, t)))
		assert.Contains(t, "No secrets found", buf.String())
		buf.Reset()
	})

	t.Run("audit --format json produces valid JSON", func(t *testing.T) {
		sec := secrets.NewAKV()
		sec.SetPassword("hunter2")
		require.NoError(t, act.Store.Set(ctx, "jsontest", sec))
		defer func() { _ = act.Store.Delete(ctx, "jsontest") }()

		outFile := t.TempDir() + "/report.json"
		require.NoError(t, act.Audit(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"format": "json", "output-file": outFile})))
		buf.Reset()

		data, err := os.ReadFile(outFile)
		require.NoError(t, err)
		var report map[string]any
		require.NoError(t, json.Unmarshal(data, &report))
		assert.Contains(t, report, "secrets")
		assert.Contains(t, report, "duration")
	})

	t.Run("audit skips symlinked secrets", func(t *testing.T) {
		sec := secrets.NewAKV()
		sec.SetPassword("Dk3!vq9#Lm2@xZ7$")
		require.NoError(t, act.Store.Set(ctx, "atlassian.com", sec))
		require.NoError(t, act.Store.Link(ctx, "atlassian.com", "trello.com"))
		defer func() {
			_ = act.Store.Delete(ctx, "trello.com")
			_ = act.Store.Delete(ctx, "atlassian.com")
		}()

		outFile := t.TempDir() + "/report.json"
		require.NoError(t, act.Audit(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"format": "json", "output-file": outFile})))
		buf.Reset()

		data, err := os.ReadFile(outFile)
		require.NoError(t, err)
		var report struct {
			Secrets map[string]struct {
				Findings map[string]any `json:"findings"`
			} `json:"secrets"`
		}
		require.NoError(t, json.Unmarshal(data, &report))
		assert.NotContains(t, report.Secrets, "trello.com")
		require.Contains(t, report.Secrets, "atlassian.com")
		assert.NotContains(t, report.Secrets["atlassian.com"].Findings, "duplicates")
	})

	t.Run("expiry is opt-in and renewal clears the finding", func(t *testing.T) {
		sec := secrets.NewAKV()
		sec.SetPassword("Dk3!vq9#Lm2@xZ7$")
		require.NoError(t, sec.Set("expire", "2000-01-01"))
		require.NoError(t, act.Store.Set(ctx, "api-token", sec))
		output := t.TempDir() + "/expiry.json"
		flags := map[string]string{"format": "json", "output-file": output}
		readFinding := func() audit.Finding {
			t.Helper()
			data, err := os.ReadFile(output)
			require.NoError(t, err)
			var report struct {
				Secrets map[string]audit.SecretReport `json:"secrets"`
			}
			require.NoError(t, json.Unmarshal(data, &report))
			assert.NotContains(t, string(data), sec.Password())

			return report.Secrets["api-token"].Findings["expiry"]
		}
		require.NoError(t, act.Audit(ctx, gptest.CliCtxWithFlags(ctx, t, flags)))
		assert.Empty(t, readFinding().Severity)
		flags["expiry-days"] = "0"
		require.NoError(t, act.Audit(ctx, gptest.CliCtxWithFlags(ctx, t, flags)))
		assert.Equal(t, "warning", readFinding().Severity)
		assert.Contains(t, readFinding().Message, "expired")
		prompts := 0
		const newToken = "NewSyntheticToken!987654321"
		renewCtx := ctxutil.WithAlwaysYes(ctx, false)
		renewCtx = ctxutil.WithStdin(renewCtx, false)
		renewCtx = termio.WithPassPromptFunc(renewCtx, func(_ context.Context, prompt string) (string, error) {
			prompts++
			assert.Contains(t, prompt, "password for api-token")

			return newToken, nil
		})
		require.NoError(t, act.Insert(renewCtx, gptest.CliCtxWithFlags(renewCtx, t, map[string]string{"force": "true"}, "api-token")))
		assert.Equal(t, 2, prompts)
		updated, err := act.Store.Get(ctx, "api-token")
		require.NoError(t, err)
		assert.Equal(t, newToken, updated.Password())
		expire, found := updated.Get("expire")
		assert.True(t, found)
		assert.Equal(t, "2000-01-01", expire)
		assert.NotContains(t, buf.String(), newToken)
		require.NoError(t, act.insertYAML(ctxutil.WithInteractive(ctx, false), "api-token", "expire", []byte("2099-01-01"), nil))
		require.NoError(t, act.Audit(ctx, gptest.CliCtxWithFlags(ctx, t, flags)))
		assert.Equal(t, "none", readFinding().Severity)

		flags["expiry-days"] = "-1"
		require.ErrorContains(t, act.Audit(ctx, gptest.CliCtxWithFlags(ctx, t, flags)), "expiry-days")
	})
}

func TestSaveReportSecurity(t *testing.T) {
	t.Parallel()

	t.Run("random temp report has suffix directly and 0600 perms", func(t *testing.T) {
		t.Parallel()

		fn, err := writeReport(func(w io.Writer) error {
			_, err := w.Write([]byte("<html>ok</html>"))

			return err
		}, "", "html")
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = os.Remove(fn)
		})

		assert.True(t, strings.HasSuffix(fn, ".html"), "expected .html suffix directly on temp file %q", fn)
		if runtime.GOOS != "windows" {
			fi, err := os.Stat(fn)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
		}
	})

	t.Run("random temp report cleaned up on write error", func(t *testing.T) {
		t.Parallel()

		fn, err := writeReport(func(io.Writer) error {
			return errors.New("render failed")
		}, "", "csv")
		require.Error(t, err)
		assert.NoFileExists(t, fn)
	})

	t.Run("explicit output file refuses symlinks and enforces 0600", func(t *testing.T) {
		t.Parallel()

		td := t.TempDir()
		outPath := filepath.Join(td, "report.csv")
		// Pre-create with loose perms to verify atomic replace tightens perms to 0600.
		require.NoError(t, os.WriteFile(outPath, []byte("old"), 0o644))

		fn, err := writeReport(func(w io.Writer) error {
			_, err := w.Write([]byte("new"))

			return err
		}, outPath, "csv")
		require.NoError(t, err)
		assert.Equal(t, outPath, fn)

		if runtime.GOOS != "windows" {
			fi, err := os.Stat(outPath)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

			target := filepath.Join(td, "target.txt")
			require.NoError(t, os.WriteFile(target, []byte("untouched"), 0o644))
			link := filepath.Join(td, "symlink.html")
			require.NoError(t, os.Symlink(target, link))

			_, err = writeReport(func(w io.Writer) error {
				_, err := w.Write([]byte("pwned"))

				return err
			}, link, "html")
			require.Error(t, err)

			got, err := os.ReadFile(target)
			require.NoError(t, err)
			assert.Equal(t, "untouched", string(got))
		}
	})
}
