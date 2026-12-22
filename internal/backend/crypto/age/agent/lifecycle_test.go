package agent

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func runTestAgent(t *testing.T, ctx context.Context, path string) (*Agent, <-chan error) {
	t.Helper()
	a := &Agent{socketPath: path}
	done := make(chan error, 1)
	go func() {
		done <- a.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		a.Shutdown(ctx)
		_ = awaitRun(t, done)
	})
	client := &Client{socketPath: path}
	require.Eventually(t, func() bool { return client.Ping() == nil }, 5*time.Second, 10*time.Millisecond)

	return a, done
}

func awaitRun(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not stop")

		return nil
	}
}

func TestShutdownOwnership(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "agent.sock")
	ctx := t.Context()
	a, done := runTestAgent(t, ctx, path)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { a.Shutdown(ctx) })
	}
	wg.Wait()
	require.NoError(t, awaitRun(t, done))
	require.NoFileExists(t, path)
	require.Equal(t, uint64(1), a.sessionGen)

	// A late quit from an old connection must not unlink the new instance.
	runTestAgent(t, ctx, path)
	a.Shutdown(ctx)
	neverStarted := &Agent{socketPath: path}
	neverStarted.Shutdown(ctx)
	require.NoError(t, neverStarted.Run(ctx))
	removeSocketIfSame(path, nil)
	client := &Client{socketPath: path}
	require.NoError(t, client.Ping())
}

func TestRemoveSocketIfSame(t *testing.T) {
	dir := shortTempDir(t)
	path := filepath.Join(dir, "agent.sock")
	other := filepath.Join(dir, "other.sock")
	ln, info, err := listenSocket(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	second, _, err := listenSocket(other)
	require.NoError(t, err)
	t.Cleanup(func() { _ = second.Close() })
	removeSocketIfSame(other, info)
	require.FileExists(t, other)

	file := filepath.Join(dir, "regular")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	regular, err := os.Lstat(file)
	require.NoError(t, err)
	removeSocketIfSame(file, regular)
	require.FileExists(t, file)
}
