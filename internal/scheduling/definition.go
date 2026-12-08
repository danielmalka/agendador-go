package scheduling

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ValidateNew is Validate plus what a definition coming from outside the job file must also satisfy.
// It does not check the schedule syntax. Every error wraps ErrInvalidJob.
func (j Job) ValidateNew() error {
	if err := j.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidJob, err)
	}
	if strings.TrimSpace(j.Name) != j.Name {
		return fmt.Errorf("%w: name %q starts or ends with a space", ErrInvalidJob, j.Name)
	}
	oneLine := map[string]string{
		"name": j.Name, "schedule": string(j.Schedule), "command": j.Command, "interpreter": j.Interpreter, "workdir": j.WorkDir,
	}
	for key := range j.Env {
		if key == "" || strings.Contains(key, "=") {
			return fmt.Errorf("%w: env key %q must be non-empty and have no '='", ErrInvalidJob, key)
		}
		oneLine[fmt.Sprintf("env key %q", key)] = key
	}
	for field, value := range oneLine {
		if !utf8.ValidString(value) || strings.ContainsFunc(value, breaksLine) {
			return fmt.Errorf("%w: %s must be valid UTF-8 without control characters", ErrInvalidJob, field)
		}
	}
	for _, value := range slices.AppendSeq(slices.Clone(j.Args), maps.Values(j.Env)) {
		if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return fmt.Errorf("%w: args and env values must be valid UTF-8 without NUL bytes", ErrInvalidJob)
		}
	}
	return nil
}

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
