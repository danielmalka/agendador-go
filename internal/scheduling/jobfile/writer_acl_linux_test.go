package jobfile

import (
	"encoding/binary"
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/trigger"
)

// posixACL builds the xattr value of "user::rw-, user:65534:r--, group::---, mask::r--, other::---".
func posixACL() []byte {
	b := binary.LittleEndian.AppendUint32(nil, 2) // version
	const undefined = 0xffffffff
	for _, e := range []struct {
		tag, perm uint16
		id        uint32
	}{{0x01, 6, undefined}, {0x02, 4, 65534}, {0x04, 0, undefined}, {0x10, 4, undefined}, {0x20, 0, undefined}} {
		b = binary.LittleEndian.AppendUint16(b, e.tag)
		b = binary.LittleEndian.AppendUint16(b, e.perm)
		b = binary.LittleEndian.AppendUint32(b, e.id)
	}
	return b
}

// A rename would drop the ACL and could leave the owning group with more access than it had.
func TestFileWithACLIsNotReplaced(t *testing.T) {
	path := writeYAML(t, seed)
	if err := syscall.Setxattr(path, "system.posix_acl_access", posixACL(), 0); err != nil {
		t.Skipf("no ACL support here: %v", err)
	}
	if w, err := OpenWriter(NewLoader(trigger.NewValidator()), path); !errors.Is(err, scheduling.ErrUnsupportedEdit) {
		if err == nil {
			_ = w.Close()
		}
		t.Fatalf("err = %v", err)
	} else if reason := PublicReason(err); reason != "the job file has a POSIX ACL" {
		t.Fatalf("reason = %q", reason)
	}
}

// The ACL check must describe the file that is being read, not whatever the path names by then.
func TestACLIsReadFromTheOpenFile(t *testing.T) {
	for _, openedHasACL := range []bool{true, false} {
		opened, swappedIn := writeYAML(t, seed), writeYAML(t, seed)
		withACL := swappedIn
		if openedHasACL {
			withACL = opened
		}
		if err := syscall.Setxattr(withACL, "system.posix_acl_access", posixACL(), 0); err != nil {
			t.Skipf("no ACL support here: %v", err)
		}
		f, err := os.Open(opened)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := os.Rename(swappedIn, opened); err != nil {
			t.Fatal(err)
		}
		if err := refuseACL(f); errors.Is(err, scheduling.ErrUnsupportedEdit) != openedHasACL {
			t.Fatalf("opened file has ACL = %v: err = %v", openedHasACL, err)
		}
	}
}
