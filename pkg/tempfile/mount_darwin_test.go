//go:build darwin

package tempfile

import (
	"context"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseDev(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		out  string
		want string
		err  bool
	}{
		{
			// hdid pads the device node with spaces and tabs.
			name: "hdid",
			out:  "/dev/disk4          \t                               \t\n",
			want: "/dev/disk4",
		},
		{
			// diskutil emits the bare device node for a --noMount ramdisk.
			name: "diskutil",
			out:  "/dev/disk4\n",
			want: "/dev/disk4",
		},
		{
			// diskutil appends a content hint and a mount point when it has them.
			name: "diskutil with content hint",
			out:  "/dev/disk4\tGUID_partition_scheme\t/Volumes/foo\n",
			want: "/dev/disk4",
		},
		{
			name: "empty",
			out:  "",
			err:  true,
		},
		{
			name: "whitespace only",
			out:  " \t\n",
			err:  true,
		},
		{
			name: "warning token instead of device",
			out:  "WARNING: deprecated\n/dev/disk4\n",
			err:  true,
		},
		{
			name: "flag-like token",
			out:  "-f\n",
			err:  true,
		},
		{
			name: "partition slice rejected",
			out:  "/dev/disk4s1\n",
			err:  true,
		},
		{
			name: "non-disk device rejected",
			out:  "/dev/null\n",
			err:  true,
		},
		{
			name: "relative path rejected",
			out:  "dev/disk4\n",
			err:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dev, err := parseDev(tc.out)
			if tc.err {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tc.want, dev)
		})
	}
}

// The ramdisk must be created completely, or its device could stay unknown and
// attached. It's ejected afterwards.
func TestNewCancelledFinishesAttach(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(config.NewContextInMemory())
	cancel()

	_, err := New(ctx, "gp-attach-")
	require.ErrorIs(t, err, context.Canceled)
	assert.ErrorContains(t, err, "failed to make filesystem on /dev/disk")
}
