//go:build integration && linux

package integration_suite

import (
	"encoding/binary"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const tickingSeed = "jobs:\n  - name: tick\n    schedule: \"@every 1s\"\n    type: command\n    command: echo\n"

// grantACL adds "user:65534:r--" to path, in the xattr format.
func grantACL(t *testing.T, path string) {
	t.Helper()
	acl := binary.LittleEndian.AppendUint32(nil, 2)
	for _, e := range [][3]uint32{{0x01, 6, 0xffffffff}, {0x02, 4, 65534}, {0x04, 0, 0xffffffff}, {0x10, 4, 0xffffffff}, {0x20, 0, 0xffffffff}} {
		acl = binary.LittleEndian.AppendUint16(acl, uint16(e[0]))
		acl = binary.LittleEndian.AppendUint16(acl, uint16(e[1]))
		acl = binary.LittleEndian.AppendUint32(acl, e[2])
	}
	if err := syscall.Setxattr(path, "system.posix_acl_access", acl, 0); err != nil {
		t.Skipf("no ACL support here: %v", err)
	}
}

func TestJobFileThatCannotBeReplacedKeepsEverythingButCreation(t *testing.T) {
	requireIntegration(t)
	bin := buildScheduler(t)
	for name, c := range map[string]struct {
		arrange func(t *testing.T, path string) string
		reason  string
	}{
		"read-only file": {func(t *testing.T, p string) string {
			if err := os.Chmod(p, 0o400); err != nil {
				t.Fatal(err)
			}
			return p
		}, "the job file is read-only"},
		"symlink": {func(t *testing.T, p string) string {
			if err := os.Symlink(p, p+".link"); err != nil {
				t.Fatal(err)
			}
			return p + ".link"
		}, "the job file is a symbolic link"},
		"ACL": {func(t *testing.T, p string) string { grantACL(t, p); return p }, "the job file has a POSIX ACL"},
	} {
		t.Run(name, func(t *testing.T) {
			config := c.arrange(t, writeConfig(t, tickingSeed))
			before, err := os.Stat(config)
			if err != nil {
				t.Fatal(err)
			}
			p := launchAt(t, bin, config, freeAddress(t))
			p.waitLog("web interface listening")
			p.waitLog(`msg="job creation is off: the job file cannot be replaced" reason="` + c.reason + `"`)

			if _, status := p.call(http.MethodGet, "/scheduler", ""); status["writable"] != false || status["jobs"] != 1.0 || status["paused"] != false {
				t.Fatalf("status = %v", status)
			}
			eventually(t, "a scheduled run in the history", func() bool { return len(p.finishedRuns("tick")) > 0 })
			status, body := p.call(http.MethodPost, "/jobs", `{"name":"n","schedule":"@daily","type":"command","command":"echo"}`)
			if status != 503 || body["code"] != "config_not_writable" {
				t.Fatalf("create: %d %v", status, body)
			}
			if status, body := p.call(http.MethodPut, "/scheduler/pause", `{"paused":true}`); status != 200 || body["paused"] != true {
				t.Fatalf("pause: %d %v", status, body)
			}
			time.Sleep(200 * time.Millisecond) // a run admitted just before the pause may still end
			paused := len(p.finishedRuns("tick"))
			time.Sleep(1500 * time.Millisecond)
			if after := len(p.finishedRuns("tick")); after != paused {
				t.Fatalf("%d runs while paused", after-paused)
			}

			p.signal()
			if code := p.exit(10 * time.Second); code != 0 {
				t.Fatalf("exit %d: %s", code, p.stderr.String())
			}
			after, err := os.Stat(config)
			content, readErr := os.ReadFile(config)
			if err != nil || readErr != nil || string(content) != tickingSeed || !after.ModTime().Equal(before.ModTime()) || after.Mode() != before.Mode() {
				t.Fatalf("job file changed: %q %v %v", content, err, readErr)
			}
			entries, err := os.ReadDir(filepath.Dir(config))
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if !strings.HasPrefix(e.Name(), "jobs.yml") || strings.HasSuffix(e.Name(), ".lock") || strings.Contains(e.Name(), "tmp") {
					t.Fatalf("left behind: %s", e.Name())
				}
			}
		})
	}
}
