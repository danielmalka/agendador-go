package jobfile

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"github.com/danielmalka/agendador-go/internal/scheduling"
)

// refuseACL fails on a file with a POSIX ACL: the standard library cannot copy it to the new file.
// It asks the open descriptor, so a path swapped meanwhile cannot answer for the file being read.
// syscall has no Fgetxattr wrapper, hence the raw call.
func refuseACL(f *os.File) error {
	name, err := syscall.BytePtrFromString("system.posix_acl_access")
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_FGETXATTR, f.Fd(), uintptr(unsafe.Pointer(name)), 0, 0, 0, 0) //nolint:gosec // G103: unsafe.Pointer is required by the fgetxattr syscall
	switch {
	case errno == 0:
		return fmt.Errorf("%w: %w: %s", scheduling.ErrUnsupportedEdit, errHasACL, f.Name())
	case errors.Is(errno, syscall.ENODATA), errors.Is(errno, syscall.ENOTSUP):
		return nil
	}
	return fmt.Errorf("read the ACL of %s: %w", f.Name(), errno)
}
