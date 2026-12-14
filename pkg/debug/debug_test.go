package debug

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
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
