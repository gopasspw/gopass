package leaf

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/internal/store/mockstore/inmem"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type spyStorage struct {
	*inmem.InMem
	path   string
	pushes int
	err    error
}

func (s *spyStorage) Path() string {
	return s.path
}

func (s *spyStorage) Push(ctx context.Context, origin, branch string) error {
	s.pushes++

	return s.err
}

type autoPushTestEnv struct {
	cfg    *config.Config
	stdout *bytes.Buffer
	stderr *bytes.Buffer
	now    *time.Time
}

func newAutoPushTestCtx(t *testing.T) (context.Context, autoPushTestEnv) {
	t.Helper()

	home := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))

	cfg := config.NewInMemory()
	var stdout, stderr bytes.Buffer
	ctx := out.WithWriter(cfg.WithConfig(t.Context()), &stdout, &stderr)

	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	autoPushMu.Lock()
	origNow := autoPushNow
	autoPushNow = func() time.Time { return now }
	autoPushMu.Unlock()
	t.Cleanup(func() {
		autoPushMu.Lock()
		autoPushNow = origNow
		autoPushMu.Unlock()
	})

	return ctx, autoPushTestEnv{
		cfg:    cfg,
		stdout: &stdout,
		stderr: &stderr,
		now:    &now,
	}
}

func TestParseAutoPushInterval(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    time.Duration
		wantErr bool
	}{
		{name: "empty uses default", raw: "", want: DefaultAutoPushInterval},
		{name: "whitespace uses default", raw: "   ", want: DefaultAutoPushInterval},
		{name: "zero disables", raw: "0", want: 0},
		{name: "zero seconds disables", raw: "0s", want: 0},
		{name: "zero minutes disables", raw: "0m", want: 0},
		{name: "negative zero disables", raw: "-0", want: 0},
		{name: "plain seconds", raw: "45", want: 45 * time.Second},
		{name: "seconds suffix", raw: "30s", want: 30 * time.Second},
		{name: "minutes suffix", raw: "5m", want: 5 * time.Minute},
		{name: "hours suffix", raw: "2h", want: 2 * time.Hour},
		{name: "days suffix", raw: "1d", want: 24 * time.Hour},
		{name: "fractional seconds", raw: "0.5s", want: 500 * time.Millisecond},
		{name: "negative integer", raw: "-10", want: DefaultAutoPushInterval, wantErr: true},
		{name: "negative duration", raw: "-5s", want: DefaultAutoPushInterval, wantErr: true},
		{name: "invalid string", raw: "soon", want: DefaultAutoPushInterval, wantErr: true},
		{name: "overflow integer", raw: "9999999999999999999999999", want: DefaultAutoPushInterval, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseAutoPushInterval(tc.raw)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestAutoPushThrottling(t *testing.T) {
	ctx, env := newAutoPushTestCtx(t)
	st := &spyStorage{
		InMem: inmem.New(),
		path:  t.TempDir(),
	}

	// First push executes immediately.
	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Equal(t, 1, st.pushes)
	assert.Empty(t, env.stdout.String())
	assert.Empty(t, env.stderr.String())

	// Second push 10 seconds later is skipped by the default 1m interval.
	*env.now = env.now.Add(10 * time.Second)
	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Equal(t, 1, st.pushes)
	assert.Empty(t, env.stdout.String())
	assert.Contains(t, env.stderr.String(), "Skipping auto-push for <root>")
	assert.Contains(t, env.stderr.String(), "next push in 50s")
	env.stderr.Reset()

	// After the interval elapses, the next write pushes again.
	*env.now = env.now.Add(50 * time.Second)
	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Equal(t, 2, st.pushes)
	assert.Empty(t, env.stderr.String())

	// Disabling throttling via autopush.interval = 0 pushes every time.
	require.NoError(t, env.cfg.SetEnv("autopush.interval", "0"))
	require.NoError(t, AutoPush(ctx, st, ""))
	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Equal(t, 4, st.pushes)
	assert.Empty(t, env.stderr.String())
}

func TestAutoPushZeroIntervalSkipsCache(t *testing.T) {
	ctx, env := newAutoPushTestCtx(t)
	require.NoError(t, env.cfg.SetEnv("autopush.interval", "0"))

	st := &spyStorage{
		InMem: inmem.New(),
		path:  t.TempDir(),
	}

	require.NoError(t, AutoPush(ctx, st, ""))
	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Equal(t, 2, st.pushes)
	assert.Empty(t, env.stderr.String())

	cacheDir := filepath.Join(os.Getenv("XDG_CACHE_HOME"), "gopass", "autopush")
	_, err := os.Stat(cacheDir)
	assert.ErrorIs(t, err, os.ErrNotExist, "expected no autopush cache dir when interval is 0")
}

func TestAutoPushDisabledAndNoNetwork(t *testing.T) {
	ctx, env := newAutoPushTestCtx(t)
	st := &spyStorage{
		InMem: inmem.New(),
		path:  t.TempDir(),
	}

	// core.autopush = false skips without calling Push.
	require.NoError(t, env.cfg.SetEnv("core.autopush", "false"))
	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Zero(t, st.pushes)
	assert.Empty(t, env.stderr.String())

	// NoNetwork skips without calling Push or recording a timestamp.
	require.NoError(t, env.cfg.SetEnv("core.autopush", "true"))
	require.NoError(t, AutoPush(ctxutil.WithNoNetwork(ctx, true), st, ""))
	assert.Zero(t, st.pushes)
	assert.Empty(t, env.stderr.String())

	// Subsequent normal call still pushes immediately.
	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Equal(t, 1, st.pushes)
}

func TestAutoPushIgnoredErrorsDoNotThrottle(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "not init", err: store.ErrGitNotInit},
		{name: "no remote", err: store.ErrGitNoRemote},
		{name: "not supported", err: backend.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, env := newAutoPushTestCtx(t)
			st := &spyStorage{
				InMem: inmem.New(),
				path:  t.TempDir(),
				err:   tc.err,
			}

			require.NoError(t, AutoPush(ctx, st, ""))
			require.NoError(t, AutoPush(ctx, st, ""))
			assert.Equal(t, 2, st.pushes)
			assert.Empty(t, env.stderr.String())
		})
	}
}

func TestAutoPushRemoteErrorStillThrottles(t *testing.T) {
	ctx, env := newAutoPushTestCtx(t)
	boom := errors.New("remote unavailable")
	st := &spyStorage{
		InMem: inmem.New(),
		path:  t.TempDir(),
		err:   boom,
	}

	err := AutoPush(ctx, st, "work")
	require.ErrorIs(t, err, boom)
	assert.Equal(t, 1, st.pushes)

	// Immediate follow-up write is throttled so a loop doesn't hammer a down remote.
	*env.now = env.now.Add(5 * time.Second)
	require.NoError(t, AutoPush(ctx, st, "work"))
	assert.Equal(t, 1, st.pushes)
	assert.Contains(t, env.stderr.String(), "Skipping auto-push for work")
}

func TestAutoPushClockMovedBackward(t *testing.T) {
	ctx, env := newAutoPushTestCtx(t)
	st := &spyStorage{
		InMem: inmem.New(),
		path:  t.TempDir(),
	}

	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Equal(t, 1, st.pushes)

	// Move clock backward so cached timestamp is in the future.
	*env.now = env.now.Add(-5 * time.Minute)
	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Equal(t, 2, st.pushes)
}

func TestAutoPushInvalidConfigWarnsAndUsesDefault(t *testing.T) {
	ctx, env := newAutoPushTestCtx(t)
	require.NoError(t, env.cfg.SetEnv("autopush.interval", "not-a-duration"))

	st := &spyStorage{
		InMem: inmem.New(),
		path:  t.TempDir(),
	}

	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Equal(t, 1, st.pushes)
	assert.Contains(t, env.stderr.String(), "Failed to parse autopush.interval")
	env.stderr.Reset()

	// Default 1m interval is still enforced.
	*env.now = env.now.Add(30 * time.Second)
	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Equal(t, 1, st.pushes)
}

func TestRecordAutoPushAndPerStoreIsolation(t *testing.T) {
	ctx, env := newAutoPushTestCtx(t)
	stA := &spyStorage{InMem: inmem.New(), path: t.TempDir()}
	stB := &spyStorage{InMem: inmem.New(), path: t.TempDir()}

	RecordAutoPush(ctx, stA)

	// Store A is throttled by the recorded push.
	*env.now = env.now.Add(10 * time.Second)
	require.NoError(t, AutoPush(ctx, stA, "a"))
	assert.Zero(t, stA.pushes)

	// Store B is unaffected and pushes immediately.
	require.NoError(t, AutoPush(ctx, stB, "b"))
	assert.Equal(t, 1, stB.pushes)
}

func TestAutoPushPerMountUserOverride(t *testing.T) {
	ctx, env := newAutoPushTestCtx(t)
	require.NoError(t, env.cfg.Set("", "store.fast.autopush.interval", "0"))

	stFast := &spyStorage{InMem: inmem.New(), path: t.TempDir()}
	stSlow := &spyStorage{InMem: inmem.New(), path: t.TempDir()}

	require.NoError(t, AutoPush(ctx, stFast, "fast"))
	require.NoError(t, AutoPush(ctx, stFast, "fast"))
	assert.Equal(t, 2, stFast.pushes)

	require.NoError(t, AutoPush(ctx, stSlow, "slow"))
	require.NoError(t, AutoPush(ctx, stSlow, "slow"))
	assert.Equal(t, 1, stSlow.pushes)
}

func TestAutoPushEmptyPathAlwaysPushes(t *testing.T) {
	ctx, env := newAutoPushTestCtx(t)
	st := &spyStorage{InMem: inmem.New(), path: ""}

	require.NoError(t, AutoPush(ctx, st, ""))
	require.NoError(t, AutoPush(ctx, st, ""))
	assert.Equal(t, 2, st.pushes)
	assert.Empty(t, env.stderr.String())
}

func TestFormatAutoPushDuration(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "<1s", formatAutoPushDuration(200*time.Millisecond, time.Minute))
	assert.Equal(t, "45s", formatAutoPushDuration(45200*time.Millisecond, time.Minute))
	assert.Equal(t, "1m0s", formatAutoPushDuration(time.Minute, time.Minute))
	assert.Equal(t, "<1ms", formatAutoPushDuration(200*time.Microsecond, 200*time.Millisecond))
	assert.Equal(t, "150ms", formatAutoPushDuration(150400*time.Microsecond, 200*time.Millisecond))
}
