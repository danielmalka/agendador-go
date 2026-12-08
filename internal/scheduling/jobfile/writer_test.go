//go:build linux || darwin

package jobfile

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/trigger"
)

const seed = "jobs:\n  - name: seed\n    schedule: \"@daily\"\n    type: command\n    command: echo\n"

func added(name string) scheduling.Job {
	return scheduling.Job{Name: name, Schedule: "@every 1h", Type: scheduling.TypeCommand, Command: "echo", Args: []string{"hi"}}
}

// openAt opens and loads a writer over an existing file.
func openAt(t *testing.T, path string) (*Writer, []scheduling.Job) {
	t.Helper()
	w, err := OpenWriter(NewLoader(trigger.NewValidator()), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	jj, err := w.Load(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return w, jj
}

func newWriter(t *testing.T, content string) (*Writer, string) {
	t.Helper()
	path := writeYAML(t, content)
	w, _ := openAt(t, path)
	return w, path
}

func publish(w *Writer, j scheduling.Job) error {
	staged, err := w.Stage(context.Background(), j)
	if err != nil {
		return err
	}
	defer staged.Discard()
	return staged.Commit()
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func names(t *testing.T, path string) (out []string) {
	t.Helper()
	jj, err := NewLoader(trigger.NewValidator()).Load(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jj {
		out = append(out, j.Name)
	}
	return out
}

// onlyFiles fails when anything but the job file and its lock is left in the directory.
func onlyFiles(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "jobs.yml" && e.Name() != "jobs.yml.lock" {
			t.Errorf("leftover %s", e.Name())
		}
	}
}

const commented = `# header of the file

jobs:
  # about first
  - name: first # on the name
    schedule: "@daily"
    type: command
    command: echo   # odd   spacing
    args: [ 'a', "b" ]
    # inside first
  # foot of first

  # about second
  - name: second
    schedule: "@hourly"
    type: command
    command: echo
    env: # about env
      Z: "1" # last key
      A: "2"
    # trailing, indented

# footer of the file
`

func TestAppendKeepsEveryExistingByte(t *testing.T) {
	for name, content := range map[string]string{
		"comments and blank lines": commented,
		"list not indented":        "jobs:\n- name: seed\n  schedule: '@daily'\n  type: command\n  command: echo\n",
		"list indented by four":    "jobs:\n    -   name: seed\n        schedule: '@daily'\n        type: command\n        command: echo\n",
		"document start marker":    "---\n" + seed,
		"no final newline":         strings.TrimSuffix(seed, "\n"),
		"windows line endings":     strings.ReplaceAll(seed, "\n", "\r\n"),
		"anchors and merge keys":   "jobs:\n  - &base\n    name: seed\n    schedule: '@daily'\n    type: command\n    command: echo\n  - <<: *base\n    name: copy\n",
		"ends in a block scalar":   "jobs:\n  - name: seed\n    schedule: '@daily'\n    type: command\n    command: sh\n    args:\n      - -c\n      - |\n        echo one\n        # not a comment\n",
	} {
		t.Run(name, func(t *testing.T) {
			w, path := newWriter(t, content)
			before := names(t, path)
			for _, n := range []string{"new-1", "new-2"} {
				previous := read(t, path)
				if err := publish(w, added(n)); err != nil {
					t.Fatal(err)
				}
				if got := read(t, path); !strings.HasPrefix(got, previous) {
					t.Fatalf("existing bytes changed:\n%s", got)
				}
			}
			if got, want := names(t, path), append(slices.Clone(before), "new-1", "new-2"); !slices.Equal(got, want) {
				t.Fatalf("jobs = %v, want %v", got, want)
			}
			if strings.Contains(content, "\r\n") && strings.Contains(strings.ReplaceAll(read(t, path), "\r\n", ""), "\n") {
				t.Error("mixed line endings")
			}
			onlyFiles(t, path)
		})
	}
}

// awkward holds values that YAML would read as something else if they were written carelessly.
var awkward = []string{"", "yes", "null", "~", "1", "1.5", "0x1F", "2026-12-07", " lead", "trail ", "a: b", "# no", "- x", "{x}", "[x]",
	"*alias", "&anchor", "!tag", "<<", "'", `"`, `\`, "a\nb", "a\nb\n", "\n", "\n\n", "  indented\n    more", "x\u0085y", "a\r\nb", "\ttab", "é 😀",
	" x", "...", "---", "%y", "@z", "`q", "|", ">", strings.Repeat("long words ", 30)}

func TestAwkwardValuesRoundTrip(t *testing.T) {
	w, path := newWriter(t, seed)
	j := added("awkward")
	j.Args = awkward
	j.Env = map[string]string{"<<": "m", "yes": "no", "null": "~", "a b": "c\nd", "#": "!"}
	j.WorkDir, j.Interpreter, j.Timeout = "/tmp/a b #c", "py: thon", 90*time.Minute
	if err := publish(w, j); err != nil {
		t.Fatal(err)
	}
	jj, err := NewLoader(trigger.NewValidator()).Load(context.Background(), path)
	if err != nil || len(jj) != 2 || !jj[1].Equivalent(j) {
		t.Fatalf("err = %v\n%q\n%q", err, jj, j)
	}
}

func FuzzAppendedJobRoundTrips(f *testing.F) {
	for _, s := range awkward {
		f.Add(s, s, s)
	}
	f.Fuzz(func(t *testing.T, name, arg, env string) {
		j := added(name)
		j.Args, j.Env = []string{arg}, map[string]string{env: arg}
		if j.ValidateNew() != nil {
			t.Skip()
		}
		out, err := appendJob([]byte(seed), j)
		if err != nil {
			t.Skipf("refused, which is safe: %v", err)
		}
		jj, err := NewLoader(trigger.NewValidator()).parse(context.Background(), "f", strings.NewReader(string(out)))
		if name == "seed" {
			return // the loader refuses the duplicate, as it must
		}
		if err != nil || len(jj) != 2 || !jj[1].Equivalent(j) {
			t.Fatalf("err = %v, jobs = %q", err, jj)
		}
	})
}

func TestUnsupportedStructuresAreReadButNotWritten(t *testing.T) {
	for name, content := range map[string]string{
		"flow list":           "jobs: [{name: seed, schedule: '@daily', type: command, command: echo}]\n",
		"flow mapping":        "{jobs: [{name: seed, schedule: '@daily', type: command, command: echo}]}\n",
		"second document":     seed + "---\nanything: true\n",
		"empty second doc":    seed + "---\n",
		"document end marker": seed + "...\n",
	} {
		t.Run(name, func(t *testing.T) {
			w, path := newWriter(t, content) // loading still works
			if err := publish(w, added("new")); !errors.Is(err, scheduling.ErrUnsupportedEdit) {
				t.Fatalf("err = %v", err)
			}
			if read(t, path) != content {
				t.Fatal("file changed")
			}
			onlyFiles(t, path)
		})
	}
}

func TestManualEditsAreDetectedAndPreserved(t *testing.T) {
	for name, edit := range map[string]func(t *testing.T, path string){
		"valid edit":    func(t *testing.T, p string) { must(t, os.WriteFile(p, []byte(seed+"# touched\n"), 0o600)) },
		"invalid edit":  func(t *testing.T, p string) { must(t, os.WriteFile(p, []byte("jobs: [\n"), 0o600)) },
		"file removed":  func(t *testing.T, p string) { must(t, os.Remove(p)) },
		"now a symlink": func(t *testing.T, p string) { must(t, os.Rename(p, p+".real")); must(t, os.Symlink(p+".real", p)) },
		"now a pipe":    func(t *testing.T, p string) { must(t, os.Remove(p)); must(t, syscall.Mkfifo(p, 0o600)) },
	} {
		t.Run(name+" before the publication", func(t *testing.T) {
			w, path := newWriter(t, seed)
			edit(t, path)
			before := snapshot(path)
			if err := w.Verify(context.Background()); !errors.Is(err, scheduling.ErrConfigChanged) {
				t.Fatalf("Verify = %v", err)
			}
			if err := publish(w, added("new")); !errors.Is(err, scheduling.ErrConfigChanged) {
				t.Fatalf("publish = %v", err)
			}
			if after := snapshot(path); after != before {
				t.Fatalf("the manual version changed: %q -> %q", before, after)
			}
		})
		t.Run(name+" between stage and commit", func(t *testing.T) {
			w, path := newWriter(t, seed)
			staged, err := w.Stage(context.Background(), added("new"))
			must(t, err)
			edit(t, path)
			before := snapshot(path)
			if err := staged.Commit(); !errors.Is(err, scheduling.ErrConfigChanged) {
				t.Fatalf("commit = %v", err)
			}
			staged.Discard()
			if after := snapshot(path); after != before {
				t.Fatalf("the manual version changed: %q -> %q", before, after)
			}
		})
	}
	t.Run("permissions tightened between stage and commit", func(t *testing.T) {
		w, path := newWriter(t, seed)
		staged, err := w.Stage(context.Background(), added("new"))
		must(t, err)
		defer staged.Discard()
		must(t, os.Chmod(path, 0o400))
		if err := staged.Commit(); !errors.Is(err, scheduling.ErrConfigChanged) {
			t.Fatalf("commit = %v", err)
		}
	})
}

// snapshot describes what is at path without following links or blocking on a pipe.
func snapshot(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return "absent"
	}
	if !info.Mode().IsRegular() {
		return info.Mode().Type().String()
	}
	b, _ := os.ReadFile(path)
	return string(b)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDiskFailuresBeforeTheRenameKeepTheFile(t *testing.T) {
	boom := errors.New("boom")
	for name, arrange := range map[string]func(t *testing.T, w *Writer, path string){
		"directory not writable": func(t *testing.T, _ *Writer, p string) {
			if os.Geteuid() == 0 {
				t.Skip("root ignores permissions")
			}
			must(t, os.Chmod(filepath.Dir(p), 0o500))
			t.Cleanup(func() { _ = os.Chmod(filepath.Dir(p), 0o700) })
		},
		"temporary file not synced": func(_ *testing.T, w *Writer, _ string) { w.syncFile = func(*os.File) error { return boom } },
		"owner not preserved":       func(_ *testing.T, w *Writer, _ string) { w.chown = func(*os.File, int, int) error { return boom } },
		"rename refused":            func(_ *testing.T, w *Writer, _ string) { w.rename = func(string, string) error { return boom } },
	} {
		t.Run(name, func(t *testing.T) {
			w, path := newWriter(t, seed)
			arrange(t, w, path)
			if err := publish(w, added("new")); !errors.Is(err, scheduling.ErrWriteFailed) {
				t.Fatalf("err = %v", err)
			}
			if read(t, path) != seed {
				t.Fatal("file changed")
			}
			onlyFiles(t, path)
			must(t, w.Verify(context.Background())) // still the applied version
		})
	}
}

func TestDirectorySyncFailureIsUncertain(t *testing.T) {
	w, path := newWriter(t, seed)
	w.syncDir = func(string) error { return errors.New("boom") }
	if err := publish(w, added("new")); !errors.Is(err, scheduling.ErrCommitUncertain) {
		t.Fatalf("err = %v", err)
	}
	if got := names(t, path); !slices.Equal(got, []string{"seed", "new"}) {
		t.Fatalf("the rename had happened: %v", got)
	}
	onlyFiles(t, path)
}

// The process dies right after the rename. The next start must load the committed job exactly once.
func TestCrashAfterTheRenameLoadsTheCommitOnce(t *testing.T) {
	if path := os.Getenv("JOBFILE_CRASH_PATH"); path != "" {
		w, _ := openAt(t, path)
		w.syncDir = func(string) error { os.Exit(7); return nil }
		_ = publish(w, added("new"))
		return
	}
	path := writeYAML(t, seed)
	child := exec.Command(os.Args[0], "-test.run=^TestCrashAfterTheRenameLoadsTheCommitOnce$")
	child.Env = append(os.Environ(), "JOBFILE_CRASH_PATH="+path)
	var exit *exec.ExitError
	if out, err := child.CombinedOutput(); !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("child: %v\n%s", err, out)
	}
	_, jj := openAt(t, path) // the dead process no longer holds the lock
	if len(jj) != 2 || jj[1].Name != "new" {
		t.Fatalf("jobs = %+v", jj)
	}
}

func TestAccessMetadataIsPreserved(t *testing.T) {
	w, path := newWriter(t, seed)
	must(t, os.Chmod(path, 0o640))
	group := os.Getegid()
	if groups, err := os.Getgroups(); err == nil {
		for _, g := range groups {
			if g != group {
				group = g
				break
			}
		}
	}
	must(t, os.Chown(path, -1, group))
	must(t, publish(w, added("new")))
	info, err := os.Stat(path)
	must(t, err)
	if info.Mode().Perm() != 0o640 || int(info.Sys().(*syscall.Stat_t).Gid) != group {
		t.Fatalf("mode = %v, gid = %d, want 0640 and %d", info.Mode(), info.Sys().(*syscall.Stat_t).Gid, group)
	}
}

func TestOpenWriterRefusesWhatItCannotReplaceSafely(t *testing.T) {
	for name, c := range map[string]struct {
		arrange func(t *testing.T, path string) string
		reason  string
	}{
		"missing file":   {func(_ *testing.T, p string) string { return p + ".none" }, "cannot be opened for replacing (no such file or directory)"},
		"directory":      {func(_ *testing.T, p string) string { return filepath.Dir(p) }, "is not a regular file"},
		"symlink":        {func(t *testing.T, p string) string { must(t, os.Symlink(p, p+".link")); return p + ".link" }, "is a symbolic link"},
		"hard link":      {func(t *testing.T, p string) string { must(t, os.Link(p, p+".other")); return p }, "more than one hard link"},
		"read-only mode": {func(t *testing.T, p string) string { must(t, os.Chmod(p, 0o444)); return p }, "is read-only"},
		"world writable directory": {func(t *testing.T, p string) string {
			must(t, os.Chmod(filepath.Dir(p), 0o777))
			return p
		}, "writable by any user"},
		"directory not writable": {func(t *testing.T, p string) string {
			if os.Geteuid() == 0 {
				t.Skip("root ignores permissions")
			}
			must(t, os.Chmod(filepath.Dir(p), 0o500))
			t.Cleanup(func() { _ = os.Chmod(filepath.Dir(p), 0o700) })
			return p
		}, "lock file cannot be created next to the job file (permission denied)"},
		"lock is a symlink": {func(t *testing.T, p string) string { must(t, os.Symlink(p, p+".lock")); return p }, "lock file cannot be created"},
	} {
		t.Run(name, func(t *testing.T) {
			path := c.arrange(t, writeYAML(t, seed))
			w, err := OpenWriter(NewLoader(trigger.NewValidator()), path)
			if err == nil {
				_ = w.Close()
				t.Fatal("opened")
			}
			if errors.Is(err, ErrLocked) {
				t.Fatalf("not a lock held by someone else: %v", err)
			}
			if reason := PublicReason(err); !strings.Contains(reason, c.reason) || strings.Contains(reason, filepath.Dir(path)) {
				t.Fatalf("reason = %q, want %q (err %v)", reason, c.reason, err)
			}
		})
	}
}

// Each half of the check matters alone: root opens a file without write bits, and a read-only mount
// keeps the bits of a file nobody can open for writing.
func TestReadOnlyIsAskedOfTheModeAndOfTheOpen(t *testing.T) {
	path := writeYAML(t, seed)
	if err := refuseReadOnly(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := refuseReadOnly(path, 0o400); !errors.Is(err, errReadOnlyFile) {
		t.Fatalf("mode without write bit: %v", err)
	}
	if err := refuseReadOnly(path+".gone", 0o600); !errors.Is(err, errReadOnlyFile) {
		t.Fatalf("cannot be opened: %v", err)
	}
}

func TestOnlyOneWriterAtATime(t *testing.T) {
	w, path := newWriter(t, seed)
	if _, err := OpenWriter(NewLoader(trigger.NewValidator()), path); !errors.Is(err, ErrLocked) {
		t.Fatalf("a second writer: %v", err)
	}
	must(t, w.Close())
	second, err := OpenWriter(NewLoader(trigger.NewValidator()), path)
	must(t, err)
	must(t, second.Close())
}

func TestWriterBelongsToOnePathAndNeedsALoad(t *testing.T) {
	path := writeYAML(t, seed)
	w, err := OpenWriter(NewLoader(trigger.NewValidator()), path)
	must(t, err)
	defer w.Close()
	if err := w.Verify(context.Background()); !errors.Is(err, scheduling.ErrConfigChanged) {
		t.Fatalf("nothing was applied yet: %v", err)
	}
	if _, err := w.Load(context.Background(), writeYAML(t, seed)); err == nil {
		t.Fatal("loaded another file")
	}
}
