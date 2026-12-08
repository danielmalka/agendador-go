//go:build linux || darwin

package jobfile

import (
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/danielmalka/agendador-go/internal/scheduling"
)

func lockFile(path string) (io.Closer, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock %s (is another scheduler publishing to this job file?): %w", path, err)
	}
	return f, nil
}

// readVersion reads a file that can be replaced by a rename without losing anything about it. It does
// not follow a link nor block on a pipe.
func readVersion(path string) (version, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return version{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return version{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() {
		return version{}, fmt.Errorf("%s is not a regular file (%v)", path, info.Mode())
	}
	if stat.Nlink > 1 {
		return version{}, fmt.Errorf("%w: %s has %d hard links", scheduling.ErrUnsupportedEdit, path, stat.Nlink)
	}
	if err := refuseACL(path); err != nil {
		return version{}, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return version{}, err
	}
	return version{data: data, mode: info.Mode(), uid: int(stat.Uid), gid: int(stat.Gid)}, nil
}
