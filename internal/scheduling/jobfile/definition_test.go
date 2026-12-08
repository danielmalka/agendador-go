package jobfile

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/trigger"
)

func decode(def string) (scheduling.Job, error) {
	return NewLoader(trigger.NewValidator()).DecodeDefinition(context.Background(), []byte(def))
}

func TestDecodeDefinitionUsesTheFieldsAndDefaultsOfTheFile(t *testing.T) {
	def := `{"name":"a","schedule":"@hourly","type":"python","command":"s.py","args":["-v"],"interpreter":"python3.12",
		"timeout":"90s","env":{"K":"v"},"workdir":"/tmp"}`
	got, err := decode(def)
	want := scheduling.Job{Name: "a", Schedule: "@hourly", Type: scheduling.TypePython, Command: "s.py", Args: []string{"-v"},
		Interpreter: "python3.12", Timeout: 90 * time.Second, Env: map[string]string{"K": "v"}, WorkDir: "/tmp"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, err = %v", got, err)
	}
	// The same document, read as a job of the YAML file, is the same job.
	jj, err := NewLoader(trigger.NewValidator()).Load(context.Background(), writeYAML(t, "jobs: ["+strings.ReplaceAll(def, "\n\t\t", "")+"]"))
	if err != nil || !jj[0].Equivalent(got) {
		t.Fatalf("file = %+v, err = %v", jj, err)
	}
}

func TestDecodeDefinitionRefuses(t *testing.T) {
	const ok = `"name":"a","schedule":"@daily","type":"command","command":"echo"`
	for name, def := range map[string]string{
		"unknown field":         `{` + ok + `,"shell":true}`,
		"field in another case": `{` + ok + `,"Command":"rm"}`,
		"duplicated field":      `{` + ok + `,"command":"rm"}`,
		"second value":          `{` + ok + `} {}`,
		"not an object":         `[{` + ok + `}]`,
		"null":                  `null`,
		"empty":                 ``,
		"yaml instead of json":  `name: a`,
		"number as argument":    `{` + ok + `,"args":[1]}`,
		"string as arguments":   `{` + ok + `,"args":"-v"}`,
		"nested env":            `{` + ok + `,"env":{"A":{"B":"c"}}}`,
		"invalid utf-8":         "{" + ok + ",\"workdir\":\"\xff\"}",
		"nul byte":              `{` + ok + `,"args":["\u0000"]}`,
		"bad timeout":           `{` + ok + `,"timeout":"5 min"}`,
		"negative timeout":      `{` + ok + `,"timeout":"-1s"}`,
		"bad schedule":          `{"name":"a","schedule":"nope","type":"command","command":"echo"}`,
		"prefix only schedule":  `{"name":"a","schedule":"TZ=UTC","type":"command","command":"echo"}`,
		"unknown type":          `{"name":"a","schedule":"@daily","type":"shell","command":"echo"}`,
		"missing name":          `{"schedule":"@daily","type":"command","command":"echo"}`,
		"too large":             `{` + ok + `,"args":["` + strings.Repeat("x", MaxDefinitionBytes) + `"]}`,
	} {
		if _, err := decode(def); !errors.Is(err, scheduling.ErrInvalidJob) {
			t.Errorf("%s: err = %v, want ErrInvalidJob", name, err)
		}
	}
}

func TestDecodeDefinitionTellsMalformedFromInvalid(t *testing.T) {
	loader := NewLoader(trigger.NewValidator())
	for body, want := range map[string]struct {
		malformed bool
		field     string
	}{
		`{`:                       {malformed: true},
		`{"name":"a","extra":1}`:  {malformed: true},
		`{"name":"a","name":"b"}`: {malformed: true},
		`{"name":1}`:              {malformed: true},
		`[]`:                      {malformed: true},
		`{"name":"a","schedule":"nope","type":"command","command":"x"}`:                 {field: "schedule"},
		`{"name":"a","schedule":"@daily","type":"command","command":"x","timeout":"y"}`: {field: "timeout"},
		`{"schedule":"@daily","type":"command","command":"x"}`:                          {field: "name"},
	} {
		_, err := loader.DecodeDefinition(context.Background(), []byte(body))
		if !errors.Is(err, scheduling.ErrInvalidJob) || errors.Is(err, scheduling.ErrMalformedJob) != want.malformed || scheduling.FieldOf(err) != want.field {
			t.Errorf("%s: field %q, err %v", body, scheduling.FieldOf(err), err)
		}
	}
}
