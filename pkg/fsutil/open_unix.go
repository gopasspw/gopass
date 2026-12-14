//go:build unix

package fsutil

import "syscall"

const openNoFollow = syscall.O_NOFOLLOW
