//go:build windows

package envfile

import "os"

func openRegularNoFollow(path string) (*os.File, error) {
	return os.Open(path)
}

func openRegularAllowSymlink(path string) (*os.File, error) {
	return os.Open(path)
}
