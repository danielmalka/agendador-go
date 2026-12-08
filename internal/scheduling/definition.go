package scheduling

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FieldError names the field of a definition that an error is about, without changing its message.
type FieldError struct {
	Field string // as written in the job file
	Err   error
}

func (e *FieldError) Error() string { return e.Err.Error() }

// Unwrap exposes the cause to errors.Is.
func (e *FieldError) Unwrap() error { return e.Err }

// InField marks err as being about field.
func InField(field string, err error) error { return &FieldError{Field: field, Err: err} }

// FieldOf returns the job field err is about, or "" when it is not about one.
func FieldOf(err error) string {
	if fe, ok := errors.AsType[*FieldError](err); ok {
		return fe.Field
	}
	return ""
}

// ValidateNew is Validate plus what a definition coming from outside the job file must also satisfy.
// It does not check the schedule syntax. Every error wraps ErrInvalidJob.
func (j Job) ValidateNew() error {
	if err := j.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidJob, err)
	}
	if strings.TrimSpace(j.Name) != j.Name {
		return InField("name", fmt.Errorf("%w: name %q starts or ends with a space", ErrInvalidJob, j.Name))
	}
	if err := j.validateOneLineFields(); err != nil {
		return err
	}
	for _, a := range j.Args {
		if !storable(a) {
			return InField("args", fmt.Errorf("%w: args must be valid UTF-8 without NUL bytes", ErrInvalidJob))
		}
	}
	for v := range maps.Values(j.Env) {
		if !storable(v) {
			return InField("env", fmt.Errorf("%w: env values must be valid UTF-8 without NUL bytes", ErrInvalidJob))
		}
	}
	return nil
}

func (j Job) validateOneLineFields() error {
	for _, f := range []struct{ field, value string }{
		{"name", j.Name}, {"schedule", string(j.Schedule)}, {"command", j.Command},
		{"interpreter", j.Interpreter}, {"workdir", j.WorkDir},
	} {
		if !oneLine(f.value) {
			return InField(f.field, fmt.Errorf("%w: %s must be valid UTF-8 without control characters", ErrInvalidJob, f.field))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(j.Env)) {
		if key == "" || strings.Contains(key, "=") || !oneLine(key) {
			return InField("env", fmt.Errorf("%w: env key %q must be non-empty valid UTF-8 without '=' or control characters", ErrInvalidJob, key))
		}
	}
	return nil
}

func oneLine(v string) bool { return utf8.ValidString(v) && !strings.ContainsFunc(v, breaksLine) }

func storable(v string) bool { return utf8.ValidString(v) && !strings.ContainsRune(v, 0) }

func breaksLine(r rune) bool {
	return unicode.IsControl(r) || r == ' ' || r == ' '
}

// Equivalent reports whether two definitions run the same thing on the same schedule: an omitted
// python interpreter equals the default one and an empty list or map equals an absent one.
func (j Job) Equivalent(o Job) bool {
	return j.Name == o.Name && j.Schedule == o.Schedule && j.Type == o.Type && j.Command == o.Command &&
		j.Timeout == o.Timeout && j.WorkDir == o.WorkDir && j.effectiveInterpreter() == o.effectiveInterpreter() &&
		slices.Equal(j.Args, o.Args) && maps.Equal(j.Env, o.Env)
}

func (j Job) effectiveInterpreter() string {
	if j.Type == TypePython && j.Interpreter == "" {
		return DefaultPythonInterpreter
	}
	return j.Interpreter
}

// clone detaches the lists and maps from the caller, so what was validated is what runs.
func (j Job) clone() Job {
	j.Args, j.Env = slices.Clone(j.Args), maps.Clone(j.Env)
	return j
}
