package agent

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/stretchr/testify/require"
)

func openAgentConn(t *testing.T, c *Client) net.Conn {
	t.Helper()
	conn, err := c.connect()
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = c.exchange(conn, "ping")
	require.NoError(t, err)

	return conn
}

func requireDisconnected(t *testing.T, conn net.Conn) {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	var buf [1]byte
	n, err := conn.Read(buf[:])
	require.Zero(t, n)
	require.Error(t, err)
	require.NotErrorIs(t, err, os.ErrDeadlineExceeded)
}

func TestQuitClosesOtherConnections(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "agent.sock")
	_, done := runTestAgent(t, t.Context(), path)
	c := &Client{socketPath: path}
	first := openAgentConn(t, c)
	second := openAgentConn(t, c)
	require.NoError(t, first.Close())
	_, err := c.exchange(second, "ping")
	require.NoError(t, err)

	// The quit sender gets its OK; other connections get no unsolicited line.
	require.NoError(t, c.Quit())
	require.NoError(t, awaitRun(t, done))
	requireDisconnected(t, second)
}

func TestConnectionLimitAndCancel(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "agent.sock")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a, done := runTestAgent(t, ctx, path)
	count := func() int {
		a.mux.Lock()
		defer a.mux.Unlock()

		return len(a.conns)
	}
	// Let the readiness probe release its slot.
	require.Eventually(t, func() bool { return count() == 0 }, time.Second, time.Millisecond)
	c := &Client{socketPath: path}
	active := make([]net.Conn, maxConcurrentConnections)
	for i := range active {
		active[i] = openAgentConn(t, c)
	}
	require.Error(t, c.Ping())
	require.NoError(t, active[0].Close())
	require.Eventually(t, func() bool { return count() == maxConcurrentConnections-1 }, time.Second, time.Millisecond)
	active[0] = openAgentConn(t, c)
	cancel()
	require.ErrorIs(t, awaitRun(t, done), context.Canceled)
	for _, conn := range active {
		requireDisconnected(t, conn)
	}
	require.Zero(t, count())
}

func TestAcceptRacingShutdown(t *testing.T) {
	a := &Agent{conns: make(map[net.Conn]struct{})}
	var wg sync.WaitGroup
	clients := make([]net.Conn, 0, maxConcurrentConnections)
	for range maxConcurrentConnections {
		client, server := net.Pipe()
		clients = append(clients, client)
		t.Cleanup(func() { _ = client.Close() })
		wg.Go(func() { a.acceptConnection(t.Context(), server) })
	}
	a.Shutdown(t.Context())
	wg.Wait()
	for _, c := range clients {
		// net.Pipe returns an error on SetReadDeadline after peer close.
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		_, err := c.Read(make([]byte, 1))
		require.Error(t, err)
		require.NotErrorIs(t, err, os.ErrDeadlineExceeded)
	}
}

func TestShutdownDuringHardwareDecrypt(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	blk := &blockingIdentity{inner: id, started: make(chan struct{}), release: make(chan struct{})}
	defer close(blk.release)
	a := &Agent{socketPath: filepath.Join(shortTempDir(t), "a.sock"), identities: []age.Identity{blk}}
	done := startTestRun(t, t.Context(), a)
	c := &Client{socketPath: a.socketPath}
	ciphertext := sessionCiphertext(t, id, "test")
	result := make(chan error, 1)
	go func() {
		_, err := c.Decrypt(ciphertext)
		result <- err
	}()
	select {
	case <-blk.started:
	case <-time.After(5 * time.Second):
		t.Fatal("decrypt did not reach identity")
	}
	// Neither the client nor Run should have to wait for a hardware touch.
	go a.Shutdown(t.Context())
	require.NoError(t, awaitRun(t, done))
	select {
	case err := <-result:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("client was not disconnected")
	}
}
