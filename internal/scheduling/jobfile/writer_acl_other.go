//go:build darwin

package jobfile

// refuseACL does nothing on macOS: its ACLs are not read by this adapter.
func refuseACL(string) error { return nil }
