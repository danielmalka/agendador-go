package jobfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// ErrLocked indicates that another writer holds the job file.
var ErrLocked = errors.New("another scheduler is publishing to this job file")

// Why OpenWriter would not take a job file. Their texts carry no path.
var (
	errSymlink       = errors.New("the job file is a symbolic link")
	errNotRegular    = errors.New("the job file is not a regular file")
	errHardLinked    = errors.New("the job file has more than one hard link")
	errHasACL        = errors.New("the job file has a POSIX ACL")
	errReadOnlyFile  = errors.New("the job file is read-only")
	errSharedDir     = errors.New("the directory of the job file is writable by any user")
	errNoLockFile    = errors.New("the lock file cannot be created next to the job file")
	errNoReplacement = errors.New("a file with the same owner and permissions cannot be created next to the job file")
)

// PublicReason says why OpenWriter refused a job file, without any path, so it can be shown to callers.
func PublicReason(err error) string {
	reason := "the job file cannot be opened for replacing"
	for _, known := range []error{
		errSymlink, errNotRegular, errHardLinked, errHasACL, errReadOnlyFile, errSharedDir, errNoLockFile, errNoReplacement,
	} {
		if errors.Is(err, known) {
			reason = known.Error()
			break
		}
	}
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		reason += " (" + errno.Error() + ")"
	}
	return reason
}

// refuseReadOnly honors a file marked or mounted read-only. A rename over it would succeed anyway when
// the directory is writable, so this has to be asked of the file itself. Opening does not alter it.
func refuseReadOnly(path string, mode fs.FileMode) error {
	if mode.Perm()&0o200 == 0 { // root could open it for writing despite this
		return fmt.Errorf("%w: %s has mode %v", errReadOnlyFile, path, mode)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0) //nolint:gosec // G703: operator-configured path; probes read-only mount, immutable flag, no permission
	if err != nil {
		return fmt.Errorf("%w: %w", errReadOnlyFile, err)
	}
	return f.Close()
}

// refuseSymlink gives a link its own reason; readVersion also refuses to follow one.
func refuseSymlink(path string) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&fs.ModeSymlink != 0 { //nolint:gosec // G703: path comes from the operator's -config flag, not from request input
		return fmt.Errorf("%w: %s", errSymlink, path)
	}
	return nil
}
