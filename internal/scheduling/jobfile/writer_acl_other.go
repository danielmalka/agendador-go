//go:build darwin

package jobfile

import "os"

// refuseACL does nothing on macOS: its ACLs are not read by this adapter.
func refuseACL(*os.File) error { return nil }
