package scheduling

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func validJob() Job {
	return Job{Name: "n", Schedule: "@daily", Type: TypeCommand, Command: "echo"}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Job)
		wantErr error
	}{
		{"valid", func(*Job) {}, nil},
		{"no name", func(j *Job) { j.Name = "" }, ErrEmptyName},
		{"no schedule", func(j *Job) { j.Schedule = "" }, ErrEmptySchedule},
		{"no command", func(j *Job) { j.Command = "" }, ErrEmptyCommand},
		{"bad type", func(j *Job) { j.Type = "ruby" }, ErrInvalidJobType},
		{"empty type", func(j *Job) { j.Type = "" }, ErrInvalidJobType},
		{"negative timeout", func(j *Job) { j.Timeout = -time.Second }, ErrNegativeTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			j := validJob()
			tt.mutate(&j)
			err := j.Validate()
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidateInvalidTypeMessage(t *testing.T) {
	j := validJob()
	j.Type = "ruby"
	if err := j.Validate(); err == nil || !strings.Contains(err.Error(), `unknown type "ruby"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestArgv(t *testing.T) {
	tests := []struct {
		name     string
		job      Job
		wantBin  string
		wantArgs []string
	}{
		{"python default interpreter", Job{Type: TypePython, Command: "a.py", Args: []string{"x"}}, "python3", []string{"a.py", "x"}},
		{"python custom interpreter", Job{Type: TypePython, Interpreter: "python3.12", Command: "a.py"}, "python3.12", []string{"a.py"}},
		{"command", Job{Type: TypeCommand, Command: "ls", Args: []string{"-l", "/"}}, "ls", []string{"-l", "/"}},
		{"command no args", Job{Type: TypeCommand, Command: "ls"}, "ls", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin, args := tt.job.Argv()
			if bin != tt.wantBin || !reflect.DeepEqual(args, tt.wantArgs) {
				t.Fatalf("got %q %v, want %q %v", bin, args, tt.wantBin, tt.wantArgs)
			}
		})
	}
}

func TestScheduleValidatorFuncPassesTheScheduleThrough(t *testing.T) {
	boom := errors.New("boom")
	var got Schedule
	v := ScheduleValidatorFunc(func(_ context.Context, s Schedule) error { got = s; return boom })
	if err := v.Validate(context.Background(), "@daily"); !errors.Is(err, boom) || got != "@daily" {
		t.Fatalf("schedule = %q, err = %v", got, err)
	}
}

func TestValidateNewRefusesWhatCannotBeRunOrStoredSafely(t *testing.T) {
	good := validJob()
	good.Args = []string{"-c", "line one\nline two\t#"}
	good.Env = map[string]string{"A_B": "x=y\nz"}
	if err := good.ValidateNew(); err != nil {
		t.Fatalf("multi-line arguments and values are legitimate: %v", err)
	}
	for name, mutate := range map[string]func(*Job){
		"empty name":              func(j *Job) { j.Name = "" },
		"blank name":              func(j *Job) { j.Name = "   " },
		"padded name":             func(j *Job) { j.Name = "a " },
		"newline in name":         func(j *Job) { j.Name = "a\nb" },
		"invalid utf-8 in name":   func(j *Job) { j.Name = "a\xff" },
		"line separator in name":  func(j *Job) { j.Name = "a b" },
		"empty schedule":          func(j *Job) { j.Schedule = "" },
		"newline in schedule":     func(j *Job) { j.Schedule = "* * *\n* *" },
		"empty command":           func(j *Job) { j.Command = "" },
		"nul in command":          func(j *Job) { j.Command = "echo\x00" },
		"unknown type":            func(j *Job) { j.Type = "shell" },
		"negative timeout":        func(j *Job) { j.Timeout = -time.Second },
		"nul in argument":         func(j *Job) { j.Args = []string{"a\x00"} },
		"invalid utf-8 argument":  func(j *Job) { j.Args = []string{"\xff"} },
		"newline in interpreter":  func(j *Job) { j.Interpreter = "py\nthon" },
		"newline in workdir":      func(j *Job) { j.WorkDir = "/tmp\n" },
		"empty env key":           func(j *Job) { j.Env = map[string]string{"": "x"} },
		"equals sign in env key":  func(j *Job) { j.Env = map[string]string{"A=B": "x"} },
		"newline in env key":      func(j *Job) { j.Env = map[string]string{"A\nB": "x"} },
		"nul in env value":        func(j *Job) { j.Env = map[string]string{"A": "\x00"} },
		"invalid utf-8 env value": func(j *Job) { j.Env = map[string]string{"A": "\xff"} },
	} {
		j := validJob()
		mutate(&j)
		if err := j.ValidateNew(); !errors.Is(err, ErrInvalidJob) {
			t.Errorf("%s: err = %v, want ErrInvalidJob", name, err)
		}
	}
}

func TestEquivalentNormalizesDefaultsAndNothingElse(t *testing.T) {
	python := Job{Name: "n", Schedule: "@daily", Type: TypePython, Command: "s.py"}
	same := python
	same.Interpreter, same.Args, same.Env = DefaultPythonInterpreter, []string{}, map[string]string{}
	if !python.Equivalent(same) || !same.Equivalent(python) {
		t.Fatal("default interpreter and empty collections are the same job")
	}
	// Every field of Job must tell two jobs apart: a field added later has to be compared too.
	fields := reflect.TypeOf(python)
	for i := range fields.NumField() {
		other := python
		switch v := reflect.ValueOf(&other).Elem().Field(i); v.Interface().(type) {
		case []string:
			v.Set(reflect.ValueOf([]string{"x"}))
		case map[string]string:
			v.Set(reflect.ValueOf(map[string]string{"x": "y"}))
		case time.Duration:
			v.Set(reflect.ValueOf(time.Second))
		default:
			v.SetString(v.String() + "x")
		}
		if python.Equivalent(other) {
			t.Errorf("field %s is not compared", fields.Field(i).Name)
		}
	}
}
