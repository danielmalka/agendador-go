// Package jobfile adapts YAML files to the scheduling.JobLoader port.
package jobfile

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/danielmalka/agendador-go/internal/scheduling"
)

// Loader implements scheduling.JobLoader.
type Loader struct {
	validateSchedule scheduling.ScheduleValidator
}

var _ scheduling.JobLoader = (*Loader)(nil)

// NewLoader builds a loader that validates schedules with the given validator.
func NewLoader(validate scheduling.ScheduleValidator) *Loader {
	return &Loader{validateSchedule: validate}
}

type fileDTO struct {
	Jobs []jobDTO `yaml:"jobs"`
}

// jobDTO is one job, in the file (YAML) and in a definition given by a caller (JSON).
type jobDTO struct {
	Name        string            `yaml:"name" json:"name"`
	Schedule    string            `yaml:"schedule" json:"schedule"`
	Type        string            `yaml:"type" json:"type"`
	Command     string            `yaml:"command" json:"command"`
	Args        []string          `yaml:"args" json:"args"`
	Interpreter string            `yaml:"interpreter" json:"interpreter"`
	Timeout     string            `yaml:"timeout" json:"timeout"`
	Env         map[string]string `yaml:"env" json:"env"`
	WorkDir     string            `yaml:"workdir" json:"workdir"`
}

// Load reads path and returns the validated jobs.
func (l *Loader) Load(ctx context.Context, path string) ([]scheduling.Job, error) {
	f, err := os.Open(path) //nolint:gosec // G304: path comes from the operator's -config flag, not from request input
	if err != nil {
		return nil, fmt.Errorf("open config: %w", err)
	}
	defer f.Close() //nolint:errcheck // read-only file, nothing to lose on close
	return l.parse(ctx, path, f)
}

// parse validates the jobs read from r; path only names them in errors.
func (l *Loader) parse(ctx context.Context, path string, r io.Reader) ([]scheduling.Job, error) {
	var file fileDTO
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(file.Jobs) == 0 {
		return nil, fmt.Errorf("%s: no jobs defined", path)
	}

	seen := make(map[string]bool, len(file.Jobs))
	jj := make([]scheduling.Job, 0, len(file.Jobs))
	for i, dto := range file.Jobs {
		label := dto.Name
		if label == "" {
			label = fmt.Sprintf("#%d", i+1)
		}
		j, err := l.toJob(ctx, dto)
		if err != nil {
			return nil, fmt.Errorf("job %q: %w", label, err)
		}
		if seen[j.Name] {
			return nil, fmt.Errorf("job %q: %w", j.Name, scheduling.ErrDuplicateJob)
		}
		seen[j.Name] = true
		jj = append(jj, j)
	}
	return jj, nil
}

// MaxDefinitionBytes bounds a definition given by a caller.
const MaxDefinitionBytes = 64 * 1024

// DecodeDefinition reads one job given by an outside caller: a JSON object with the fields, types and
// defaults of a job in the file. Unknown, repeated or differently cased fields are refused. Every error
// wraps scheduling.ErrInvalidJob.
func (l *Loader) DecodeDefinition(ctx context.Context, data []byte) (scheduling.Job, error) {
	if len(data) > MaxDefinitionBytes {
		return scheduling.Job{}, fmt.Errorf("%w: %d bytes, at most %d", scheduling.ErrInvalidJob, len(data), MaxDefinitionBytes)
	}
	var dto jobDTO
	if err := json.Unmarshal(data, &dto, json.RejectUnknownMembers(true)); err != nil {
		return scheduling.Job{}, fmt.Errorf("%w: %w: %w", scheduling.ErrInvalidJob, scheduling.ErrMalformedJob, err)
	}
	j, err := l.toJob(ctx, dto)
	if err != nil {
		return scheduling.Job{}, fmt.Errorf("%w: %w", scheduling.ErrInvalidJob, err)
	}
	if err := j.ValidateNew(); err != nil {
		return scheduling.Job{}, err
	}
	return j, nil
}

func (l *Loader) toJob(ctx context.Context, dto jobDTO) (scheduling.Job, error) {
	j := scheduling.Job{
		Name:        dto.Name,
		Schedule:    scheduling.Schedule(dto.Schedule),
		Type:        scheduling.JobType(dto.Type),
		Command:     dto.Command,
		Args:        dto.Args,
		Interpreter: dto.Interpreter,
		Env:         dto.Env,
		WorkDir:     dto.WorkDir,
	}
	if dto.Timeout != "" {
		d, err := time.ParseDuration(dto.Timeout)
		if err != nil {
			return scheduling.Job{}, scheduling.InField("timeout", fmt.Errorf("invalid timeout: %w", err))
		}
		j.Timeout = d
	}
	if err := j.Validate(); err != nil {
		return scheduling.Job{}, err
	}
	if err := l.validateSchedule.Validate(ctx, j.Schedule); err != nil {
		return scheduling.Job{}, scheduling.InField("schedule", fmt.Errorf("invalid schedule %q: %w", j.Schedule, err))
	}
	return j, nil
}
