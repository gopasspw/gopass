package debug

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func BenchmarkLogging(b *testing.B) {
	b.Setenv("GOPASS_DEBUG", "true")

	initDebug()

	for i := 0; i < b.N; i++ { //nolint:intrange // b.N is evaluated at each iteration.
		Log("string")
	}
}

func BenchmarkNoLogging(b *testing.B) {
	_ = os.Unsetenv("GOPASS_DEBUG")

	initDebug()

	for i := 0; i < b.N; i++ { //nolint:intrange // b.N is evaluated at each iteration.
		Log("string")
	}
}

// can not import out.Secret.
type testSecret string

func (t testSecret) SafeStr() string {
	return "(elided)"
}

type testShort string

func (t testShort) Str() string {
	return "shorter"
}

func TestDebug(t *testing.T) {
	td := t.TempDir()
	t.Cleanup(func() {
		initDebug()
	})

	fn := filepath.Join(td, "gopass.log")
	t.Setenv("GOPASS_DEBUG_LOG", fn)
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "false")

	// it's been already initialized, need to re-init
	assert.True(t, initDebug())

	Log("foo")
	Log("%s", testSecret("secret"))
	Log("%s", testShort("toolong"))

	buf, err := os.ReadFile(fn)
	require.NoError(t, err)

	logStr := string(buf)
	assert.Contains(t, logStr, "foo")
	assert.NotEqual(t, "true", os.Getenv("GOPASS_DEBUG_LOG_SECRETS"))
	assert.NotContains(t, logStr, "secret")
	assert.NotContains(t, logStr, "toolong")
	assert.Contains(t, logStr, "shorter")
}

func TestDebugSecret(t *testing.T) {
	td := t.TempDir()
	t.Cleanup(func() {
		initDebug()
	})

	fn := filepath.Join(td, "gopass.log")
	t.Setenv("GOPASS_DEBUG_LOG", fn)
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "true")

	// it's been already initialized, need to re-init
	assert.True(t, initDebug())

	assert.True(t, opts.logSecrets)

	Log("foo")
	Log("%s", testSecret("secret"))

	buf, err := os.ReadFile(fn)
	require.NoError(t, err)

	logStr := string(buf)
	assert.Contains(t, logStr, "foo")
	assert.Contains(t, logStr, "secret")
}

func TestDebugFilter(t *testing.T) {
	td := t.TempDir()
	t.Cleanup(func() {
		initDebug()
	})

	fn := filepath.Join(td, "gopass.log")
	t.Setenv("GOPASS_DEBUG_LOG", fn)
	t.Setenv("GOPASS_DEBUG_FUNCS", "TestDebugFilter")
	t.Setenv("GOPASS_DEBUG_FILES", "debug_test.go")

	buf := &bytes.Buffer{}
	Stderr = buf
	defer func() {
		Stderr = os.Stderr
	}()

	// it's been already initialized, need to re-init
	assert.True(t, initDebug())

	Log("foo")
	Log("%s", testSecret("secret"))

	fbuf, err := os.ReadFile(fn)
	require.NoError(t, err)

	logStr := string(fbuf)
	assert.Contains(t, logStr, "foo")

	stderrStr := buf.String()
	assert.Contains(t, stderrStr, "TestDebugFilter")
}

func TestDebugEscapesControlCharacters(t *testing.T) {
	td := t.TempDir()
	t.Cleanup(func() {
		initDebug()
	})

	fn := filepath.Join(td, "gopass.log")
	t.Setenv("GOPASS_DEBUG_LOG", fn)

	assert.True(t, initDebug())

	Log("Skipping %s", "a\x1b[2J\n1\tforged\trecord\u009b")
	Log("100%% of %d\n", 1)
	Log("Skipping %s", "foo\n")

	buf, err := os.ReadFile(fn)
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSuffix(string(buf), "\n"), "\n")
	require.Len(t, lines, 3)
	assert.True(t, strings.HasSuffix(lines[0], "\tSkipping a\\x1b[2J\\n1\\tforged\\trecord\\u009b"), lines[0])
	assert.True(t, strings.HasSuffix(lines[1], "\t100% of 1"), lines[1])
	assert.True(t, strings.HasSuffix(lines[2], "\tSkipping foo\\n"), lines[2])
}

func TestParseLogSecretsStrict(t *testing.T) {
	t.Cleanup(func() {
		initDebug()
	})

	for _, tc := range []struct {
		val  string
		want bool
	}{
		{"", false},
		{"   ", false},
		{"0", false},
		{"false", false},
		{"FALSE", false},
		{"no", false},
		{"off", false},
		{"anything", false},
		{"2", false},
		{"1", true},
		{" 1 ", true},
		{"true", true},
		{"TRUE", true},
		{" True ", true},
	} {
		t.Run("val="+tc.val, func(t *testing.T) {
			assert.Equal(t, tc.want, ParseLogSecrets(tc.val))

			td := t.TempDir()
			t.Cleanup(func() {
				initDebug()
			})
			fn := filepath.Join(td, "gopass.log")
			t.Setenv("GOPASS_DEBUG_LOG", fn)
			t.Setenv("GOPASS_DEBUG_LOG_SECRETS", tc.val)
			require.True(t, initDebug())
			assert.Equal(t, tc.want, IsLogSecretsEnabled())

			Log("value=%s", testSecret("TOP_SECRET_SENTINEL"))

			data, err := os.ReadFile(fn)
			require.NoError(t, err)
			if tc.want {
				assert.Contains(t, string(data), "TOP_SECRET_SENTINEL")
			} else {
				assert.NotContains(t, string(data), "TOP_SECRET_SENTINEL")
				assert.Contains(t, string(data), "(elided)")
			}
		})
	}
}

func TestParseFilterEmptyAndDeterministic(t *testing.T) {
	t.Cleanup(func() {
		initDebug()
	})

	for _, val := range []string{",", ",,", " ", "foo,", ",bar", "-", "+", "-,+,foo"} {
		t.Setenv("GOPASS_DEBUG_FUNCS", val)
		t.Setenv("GOPASS_DEBUG_FILES", val)
		assert.NotPanics(t, func() {
			_ = parseFilter("GOPASS_DEBUG_FUNCS", padFunc)
			_ = parseFilter("GOPASS_DEBUG_FILES", padFile)
		})
	}

	t.Setenv("GOPASS_DEBUG_FUNCS", "foo*,-foobar")
	rules := parseFilter("GOPASS_DEBUG_FUNCS", padFunc)
	for range 20 {
		assert.True(t, checkFilter(rules, "foobaz"))
		assert.False(t, checkFilter(rules, "foobar"))
	}

	t.Setenv("GOPASS_DEBUG_FUNCS", "all,-secret*")
	rules = parseFilter("GOPASS_DEBUG_FUNCS", padFunc)
	assert.True(t, checkFilter(rules, "otherFunc"))
	assert.False(t, checkFilter(rules, "secretFunc"))

	t.Setenv("GOPASS_DEBUG_FUNCS", "-secret*,all")
	rules = parseFilter("GOPASS_DEBUG_FUNCS", padFunc)
	assert.True(t, checkFilter(rules, "otherFunc"))
	assert.False(t, checkFilter(rules, "secretFunc"))

	t.Setenv("GOPASS_DEBUG_FILES", "all,-secret.go")
	fileRules := parseFilter("GOPASS_DEBUG_FILES", padFile)
	assert.True(t, checkFilter(fileRules, "pkg/other.go:10"))
	assert.False(t, checkFilter(fileRules, "pkg/secret.go:10"))
}

func TestOpenLogFileSecurity(t *testing.T) {
	td := t.TempDir()

	// Normal creation and append without truncation.
	logPath := filepath.Join(td, "debug.log")
	f, err := openLogFile(logPath)
	require.NoError(t, err)
	_, err = f.WriteString("first\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f2, err := openLogFile(logPath)
	require.NoError(t, err)
	_, err = f2.WriteString("second\n")
	require.NoError(t, err)
	require.NoError(t, f2.Close())

	got, err := os.ReadFile(logPath)
	require.NoError(t, err)
	assert.Equal(t, "first\nsecond\n", string(got))

	// Reject directory (non-regular file).
	_, err = openLogFile(td)
	require.Error(t, err)

	if runtime.GOOS == "windows" {
		return
	}

	// Verify 0600 permissions on created file.
	fi, err := os.Stat(logPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

	// Reject symlink and do not touch its target.
	target := filepath.Join(td, "target.txt")
	require.NoError(t, os.WriteFile(target, []byte("untouched"), 0o600))
	link := filepath.Join(td, "link.log")
	require.NoError(t, os.Symlink(target, link))

	_, err = openLogFile(link)
	require.Error(t, err)
	targetContent, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "untouched", string(targetContent))

	// Auto-tighten pre-existing overly permissive file (0644 -> 0600).
	loose := filepath.Join(td, "loose.log")
	require.NoError(t, os.WriteFile(loose, []byte("old"), 0o644))
	require.NoError(t, os.Chmod(loose, 0o644))

	lf, err := openLogFile(loose)
	require.NoError(t, err)
	require.NoError(t, lf.Close())
	fi, err = os.Stat(loose)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
}

func TestDebugConcurrentStderr(t *testing.T) {
	td := t.TempDir()
	t.Cleanup(func() {
		Stderr = os.Stderr
		initDebug()
	})

	fn := filepath.Join(td, "concurrent.log")
	t.Setenv("GOPASS_DEBUG_LOG", fn)
	t.Setenv("GOPASS_DEBUG_FUNCS", "all")

	buf := &bytes.Buffer{}
	Stderr = buf
	require.True(t, initDebug())

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 25 {
				Log("msg %s", testSecret("CONCURRENT_SECRET"))
			}
		})
	}
	wg.Wait()

	assert.NotContains(t, buf.String(), "CONCURRENT_SECRET")
}
