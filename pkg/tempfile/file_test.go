package tempfile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Example() {
	ctx := config.NewContextInMemory()

	tempfile, err := New(ctx, "gopass-secure-")
	if err != nil {
		panic(err)
	}

	defer func() {
		if err := tempfile.Remove(ctx); err != nil {
			panic(err)
		}
	}()

	fmt.Fprintln(tempfile, "foobar")

	if err := tempfile.Close(); err != nil {
		panic(err)
	}

	out, err := os.ReadFile(tempfile.Name())
	if err != nil {
		panic(err)
	}

	fmt.Println(string(out))

	// Output: foobar
}

func TestTempdirBase(t *testing.T) {
	t.Parallel()

	tempdir := t.TempDir()
	require.NotEmpty(t, tempdir)

	defer func() {
		_ = os.RemoveAll(tempdir)
	}()
}

func TestTempdirBaseEmpty(t *testing.T) {
	oldShm := shmDir
	defer func() {
		shmDir = oldShm
	}()

	shmDir = "/this/should/not/exist"

	assert.Empty(t, tempdirBase())
}

func TestTempFiler(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()

	// regular tempfile
	tf, err := New(ctx, "gp-test-")
	require.NoError(t, err)

	defer func() {
		require.NoError(t, tf.Remove(ctx))
	}()

	t.Logf("Name: %s", tf.Name())
	_, err = fmt.Fprintf(tf, "foobar")
	require.NoError(t, err)

	// uninitialized tempfile
	utf := File{}
	assert.Empty(t, utf.Name())
	_, err = utf.Write([]byte("foo"))
	require.Error(t, err)
	require.NoError(t, utf.Remove(ctx))
	require.NoError(t, utf.Close())
}

func TestGlobalPrefix(t *testing.T) {
	assertPrefix := func(file *File, prefix string) {
		requirePrefix := filepath.Join(tempdirBase(), prefix)
		fileOrDirName := file.Name()

		if runtime.GOOS != "linux" {
			dir := filepath.Dir(fileOrDirName)
			fileOrDirName = filepath.Base(dir)
		}

		assert.True(t, strings.HasPrefix(fileOrDirName, requirePrefix))
	}
	ctx := config.NewContextInMemory()

	assert.Empty(t, globalPrefix)

	// without global prefix
	withoutGlobalPrefix, err := New(ctx, "some-prefix")
	require.NoError(t, err)

	defer func() {
		require.NoError(t, withoutGlobalPrefix.Remove(ctx))
	}()

	assertPrefix(withoutGlobalPrefix, "some-prefix")

	// with global prefix
	globalPrefix = "global-prefix."
	withGlobalPrefix, err := New(ctx, "some-prefix")
	require.NoError(t, err)

	defer func() {
		globalPrefix = ""

		require.NoError(t, withGlobalPrefix.Remove(ctx))
	}()

	assertPrefix(withGlobalPrefix, "global-prefix.some-prefix")
}

func TestRemoveWithCancelledContext(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	tf, err := New(ctx, "gp-cancel-")
	require.NoError(t, err)

	_, err = tf.Write([]byte("top-secret"))
	require.NoError(t, err)

	secretPath := tf.Name()
	dirPath := tf.dir

	origUnmount := tf.unmount
	var sawLiveCtx bool
	tf.unmountFn = func(uctx context.Context) error {
		sawLiveCtx = uctx.Err() == nil
		_, statErr := os.Stat(secretPath)
		assert.True(t, os.IsNotExist(statErr), "secret file must be unlinked before unmount")

		return origUnmount(uctx)
	}

	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()

	require.NoError(t, tf.Remove(cancelCtx))
	assert.True(t, sawLiveCtx, "unmount must receive a non-cancelled cleanup context")
	_, err = os.Stat(dirPath)
	assert.True(t, os.IsNotExist(err))
}

func TestRemoveUnlinksSecretBeforeUnmountFailure(t *testing.T) {
	t.Parallel()

	ctx := config.NewContextInMemory()
	tf, err := New(ctx, "gp-unmount-err-")
	require.NoError(t, err)

	_, err = tf.Write([]byte("plaintext-secret"))
	require.NoError(t, err)

	secretPath := tf.Name()
	dirPath := tf.dir
	t.Cleanup(func() {
		_ = tf.unmount(context.Background())
		_ = os.RemoveAll(dirPath)
	})

	// Also place a sibling file as `gopass env --file` does.
	siblingPath := filepath.Join(dirPath, "secret-0")
	require.NoError(t, os.WriteFile(siblingPath, []byte("extra-secret"), 0o600))

	tf.ramBacked = false
	tf.unmountFn = func(context.Context) error {
		return errors.New("busy mount")
	}

	err = tf.Remove(ctx)
	require.Error(t, err)

	_, statErr := os.Stat(secretPath)
	assert.True(t, os.IsNotExist(statErr), "secret file must be removed even when unmount fails")
	_, statErr = os.Stat(siblingPath)
	assert.True(t, os.IsNotExist(statErr), "sibling secret files must be removed even when unmount fails")
}
