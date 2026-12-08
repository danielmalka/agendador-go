package main

import (
	"encoding/binary"
	"syscall"
	"testing"
)

func TestWebStartsWithCreationOffWhenTheFileHasAnACL(t *testing.T) {
	path := jobsFile(t, tickJob)
	// "user::rw-, user:65534:r--, group::---, mask::r--, other::---" in the xattr format.
	acl := binary.LittleEndian.AppendUint32(nil, 2)
	for _, e := range [][3]uint32{{0x01, 6, 0xffffffff}, {0x02, 4, 65534}, {0x04, 0, 0xffffffff}, {0x10, 4, 0xffffffff}, {0x20, 0, 0xffffffff}} {
		acl = binary.LittleEndian.AppendUint16(acl, uint16(e[0]))
		acl = binary.LittleEndian.AppendUint16(acl, uint16(e[1]))
		acl = binary.LittleEndian.AppendUint32(acl, e[2])
	}
	if err := syscall.Setxattr(path, "system.posix_acl_access", acl, 0); err != nil {
		t.Skipf("no ACL support here: %v", err)
	}
	expectCreationOff(t, path, "the job file has a POSIX ACL")
}
