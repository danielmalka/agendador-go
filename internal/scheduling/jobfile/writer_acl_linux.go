package jobfile

import (
	"errors"
	"fmt"
	"syscall"

	"github.com/danielmalka/agendador-go/internal/scheduling"
)

// refuseACL fails on a file with a POSIX ACL: the standard library cannot copy it to the new file.
func refuseACL(path string) error {
	_, err := syscall.Getxattr(path, "system.posix_acl_access", nil)
	switch {
	case err == nil:
		return fmt.Errorf("%w: %s has a POSIX ACL", scheduling.ErrUnsupportedEdit, path)
	case errors.Is(err, syscall.ENODATA), errors.Is(err, syscall.ENOTSUP):
		return nil
	}
	return fmt.Errorf("read the ACL of %s: %w", path, err)
}
