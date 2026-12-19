//go:build unix

package state

import "os"

// EnsurePrivateDir creates dir if absent and enforces mode 0700.
func EnsurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// RestrictFileOwner enforces mode 0600 on path.
func RestrictFileOwner(path string) error {
	return os.Chmod(path, 0o600)
}

func replaceFile(src, dst string) error {
	return os.Rename(src, dst)
}
