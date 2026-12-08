package jobfile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/danielmalka/agendador-go/internal/scheduling"
)

// Writer is the loader and the only publisher of one job file. It holds an exclusive cooperative lock
// on "<path>.lock" until Close. Editors that ignore the lock are detected by the content hash, except in
// the instant between the last check and the rename. It is not safe for concurrent use.
type Writer struct {
	loader *Loader
	path   string
	lock   io.Closer
	sum    [sha256.Size]byte // of the applied version; zero until Load

	// Disk operations, replaced by tests to fail on demand.
	chown    func(f *os.File, uid, gid int) error
	syncFile func(f *os.File) error
	rename   func(oldPath, newPath string) error
	syncDir  func(dir string) error
}

var (
	_ scheduling.JobLoader    = (*Writer)(nil)
	_ scheduling.JobPublisher = (*Writer)(nil)
)

// version is the job file at one instant.
type version struct {
	data     []byte
	mode     fs.FileMode
	uid, gid int
}

// OpenWriter takes the lock and proves that path can be replaced keeping its owner and permissions: a
// regular file (not a link), not read-only, without extra hard links or ACL, in a directory others
// cannot write to. PublicReason words a refusal; ErrLocked means another writer holds the file.
func OpenWriter(l *Loader, path string) (*Writer, error) {
	if err := refuseSymlink(path); err != nil {
		return nil, err
	}
	base, err := readVersion(path)
	if err != nil {
		return nil, fmt.Errorf("open job file for publishing: %w", err)
	}
	if err := refuseReadOnly(path, base.mode); err != nil {
		return nil, err
	}
	dir, err := os.Stat(filepath.Dir(path)) //nolint:gosec // G703: path comes from the operator's -config flag, not from request input
	if err != nil {
		return nil, fmt.Errorf("open job file directory: %w", err)
	}
	if dir.Mode().Perm()&0o002 != 0 {
		return nil, fmt.Errorf("%w: %s (%v)", errSharedDir, path, dir.Mode())
	}
	lock, err := lockFile(path + ".lock")
	if err != nil {
		return nil, err
	}
	w := &Writer{
		loader: l, path: path, lock: lock,
		chown: (*os.File).Chown, syncFile: (*os.File).Sync, rename: os.Rename, syncDir: syncDirectory,
	}
	probe, err := w.writeAside(base.data, base)
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("%w: %w", errNoReplacement, err)
	}
	if err := os.Remove(probe); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("remove probe file: %w", err)
	}
	return w, nil
}

// Close releases the lock. The lock file stays: removing it would let two writers lock different files.
func (w *Writer) Close() error { return w.lock.Close() }

// Load reads the jobs and remembers this version as the applied one.
func (w *Writer) Load(ctx context.Context, path string) ([]scheduling.Job, error) {
	if path != w.path {
		return nil, fmt.Errorf("writer of %s cannot load %s", w.path, path)
	}
	v, err := readVersion(path)
	if err != nil {
		return nil, fmt.Errorf("open config: %w", err)
	}
	jj, err := w.loader.parse(ctx, path, bytes.NewReader(v.data))
	if err != nil {
		return nil, err
	}
	w.sum = sha256.Sum256(v.data)
	return jj, nil
}

// Verify implements scheduling.JobPublisher.
func (w *Writer) Verify(context.Context) error {
	_, err := w.applied()
	return err
}

// applied returns the file as it is now, only if its content is still the applied version.
func (w *Writer) applied() (version, error) {
	v, err := readVersion(w.path)
	switch {
	case errors.Is(err, scheduling.ErrUnsupportedEdit):
		return version{}, err
	case err != nil:
		return version{}, fmt.Errorf("%w: %w", scheduling.ErrConfigChanged, err)
	case sha256.Sum256(v.data) != w.sum:
		return version{}, fmt.Errorf("%w: %s differs from the applied version", scheduling.ErrConfigChanged, w.path)
	}
	return v, nil
}

// Stage writes the file with j appended to a temporary file next to it, synced and with the same
// owner and permissions.
func (w *Writer) Stage(ctx context.Context, j scheduling.Job) (scheduling.StagedJob, error) {
	base, err := w.applied()
	if err != nil {
		return nil, err
	}
	next, err := w.extend(ctx, base.data, j)
	if err != nil {
		return nil, err
	}
	temp, err := w.writeAside(next, base)
	if err != nil {
		return nil, err
	}
	return &stagedFile{writer: w, base: base, temp: temp, sum: sha256.Sum256(next)}, nil
}

// extend appends j and proves with the strict loader that the result is the same jobs plus j.
func (w *Writer) extend(ctx context.Context, data []byte, j scheduling.Job) ([]byte, error) {
	before, err := w.loader.parse(ctx, w.path, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", scheduling.ErrUnsupportedEdit, err)
	}
	next, err := appendJob(data, j)
	if err != nil {
		return nil, err
	}
	after, err := w.loader.parse(ctx, w.path, bytes.NewReader(next))
	if err != nil {
		return nil, fmt.Errorf("%w: appending breaks the file: %w", scheduling.ErrUnsupportedEdit, err)
	}
	if len(after) != len(before)+1 || !reflect.DeepEqual(after[:len(before)], before) || !after[len(before)].Equivalent(j) {
		return nil, fmt.Errorf("%w: appending to %s would not add exactly job %q", scheduling.ErrUnsupportedEdit, w.path, j.Name)
	}
	return next, nil
}

// appendJob returns data followed by j as one more item of the jobs list. The existing bytes are not
// re-encoded: yaml.v3 moves comments from one node to another when it renders a parsed tree.
func appendJob(data []byte, j scheduling.Job) ([]byte, error) {
	list, err := jobsList(data)
	if err != nil {
		return nil, err
	}
	item, err := encodeItem(j)
	if err != nil {
		return nil, err
	}
	indent, newline := strings.Repeat(" ", list.Column-1), "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		newline = "\r\n"
	}
	out := bytes.Clone(data)
	if !bytes.HasSuffix(out, []byte("\n")) {
		out = append(out, newline...)
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(item, "\n"), "\n") {
		if line != "" {
			line = indent + line
		}
		out = append(out, line+newline...)
	}
	return out, nil
}

// jobsList finds the jobs list of a single-document file written in block style, the only shape that
// can grow by appending lines. A list taken from an alias or written between brackets is refused.
func jobsList(data []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, second yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%w: %w", scheduling.ErrUnsupportedEdit, err)
	}
	if err := dec.Decode(&second); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: more than one YAML document", scheduling.ErrUnsupportedEdit)
	}
	if len(doc.Content) == 1 && doc.Content[0].Style&yaml.FlowStyle == 0 {
		root := doc.Content[0]
		for i := 0; i+1 < len(root.Content); i += 2 {
			list := root.Content[i+1]
			if root.Content[i].Value == "jobs" && list.Kind == yaml.SequenceNode && list.Style&yaml.FlowStyle == 0 {
				return list, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: jobs is not a list written one item per line", scheduling.ErrUnsupportedEdit)
}

// encodeItem renders j as a one-item list. The nodes are built by hand because yaml.v3 corrupts some
// strings when it marshals a struct: it drops leading blanks and line breaks of multi-line values.
// A field of Job missing here makes extend refuse the publication, since Equivalent compares them all.
func encodeItem(j scheduling.Job) (string, error) {
	item := &yaml.Node{Kind: yaml.MappingNode}
	add := func(key string, value *yaml.Node) { item.Content = append(item.Content, text(key), value) }
	add("name", text(j.Name))
	add("schedule", text(string(j.Schedule)))
	add("type", text(string(j.Type)))
	add("command", text(j.Command))
	if len(j.Args) > 0 {
		args := &yaml.Node{Kind: yaml.SequenceNode}
		for _, a := range j.Args {
			args.Content = append(args.Content, text(a))
		}
		add("args", args)
	}
	if j.Interpreter != "" {
		add("interpreter", text(j.Interpreter))
	}
	if j.Timeout != 0 {
		add("timeout", text(j.Timeout.String()))
	}
	if len(j.Env) > 0 {
		env := &yaml.Node{Kind: yaml.MappingNode}
		for _, key := range slices.Sorted(maps.Keys(j.Env)) {
			env.Content = append(env.Content, text(key), text(j.Env[key]))
		}
		add("env", env)
	}
	if j.WorkDir != "" {
		add("workdir", text(j.WorkDir))
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := errors.Join(enc.Encode(&yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{item}}), enc.Close()); err != nil {
		return "", fmt.Errorf("%w: encode job %q: %w", scheduling.ErrWriteFailed, j.Name, err)
	}
	return out.String(), nil
}

// text is a string scalar. The encoder quotes what would read as another type, except a literal "<<",
// which bare is a merge key. That one and anything with a line break (escaped there) get double quotes.
func text(v string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
	if v == "<<" || strings.ContainsAny(v, "\n\r\u0085\u2028\u2029") {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}

// writeAside creates an exclusive temporary file in the job file's directory holding data with the
// access metadata of like. It removes the file when anything fails.
func (w *Writer) writeAside(data []byte, like version) (path string, err error) {
	f, err := os.CreateTemp(filepath.Dir(w.path), "."+filepath.Base(w.path)+".tmp-*")
	if err != nil {
		return "", fmt.Errorf("%w: %w", scheduling.ErrWriteFailed, err)
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name()) //nolint:gosec // G703: temp file we just created next to the operator-configured job file
			err = fmt.Errorf("%w: %w", scheduling.ErrWriteFailed, err)
		}
	}()
	// chown before chmod: changing the owner clears the setuid and setgid bits.
	if err := w.chown(f, like.uid, like.gid); err != nil {
		return "", fmt.Errorf("keep owner %d:%d: %w", like.uid, like.gid, err)
	}
	if err := f.Chmod(like.mode); err != nil {
		return "", fmt.Errorf("keep mode %v: %w", like.mode, err)
	}
	if _, err := f.Write(data); err != nil {
		return "", err
	}
	if err := w.syncFile(f); err != nil {
		return "", fmt.Errorf("sync temporary file: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	// A default ACL on the directory would give the new file access the old one did not have.
	if _, err := readVersion(f.Name()); err != nil {
		return "", err
	}
	return f.Name(), nil
}

type stagedFile struct {
	writer *Writer
	base   version
	temp   string // empty once renamed or discarded
	sum    [sha256.Size]byte
}

// Commit checks the file once more, renames the temporary file over it and syncs the directory.
func (s *stagedFile) Commit() error {
	now, err := s.writer.applied()
	if err != nil {
		return err
	}
	if now.mode != s.base.mode || now.uid != s.base.uid || now.gid != s.base.gid {
		return fmt.Errorf("%w: owner or permissions of %s changed", scheduling.ErrConfigChanged, s.writer.path)
	}
	if err := s.writer.rename(s.temp, s.writer.path); err != nil {
		return fmt.Errorf("%w: %w", scheduling.ErrWriteFailed, err)
	}
	s.temp, s.writer.sum = "", s.sum
	if err := s.writer.syncDir(filepath.Dir(s.writer.path)); err != nil {
		return fmt.Errorf("%w: sync directory: %w", scheduling.ErrCommitUncertain, err)
	}
	return nil
}

// Discard removes the temporary file this value created, if it was not renamed.
func (s *stagedFile) Discard() {
	if s.temp != "" {
		_ = os.Remove(s.temp)
		s.temp = ""
	}
}

func syncDirectory(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // G304: dir is the operator-configured jobs directory, not request input
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
