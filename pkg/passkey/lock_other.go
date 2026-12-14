//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly && !windows

package passkey

func acquireStoreLock(string) (func(), error) {
	return func() {}, nil
}
