//go:build !unix

package api

import "io/fs"

func writableByUserOnly(fs.FileInfo) error {
	return nil
}
