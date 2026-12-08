//go:build !linux && !darwin

package jobfile

import (
	"errors"
	"io"
)

var errNoPublishing = errors.New("publishing to the job file is supported on Linux and macOS only")

func lockFile(string) (io.Closer, error) { return nil, errNoPublishing }

func readVersion(string) (version, error) { return version{}, errNoPublishing }
