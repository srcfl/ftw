// Package bootincident stores one local observation of a Core boot or exit.
package bootincident

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

const Filename = "boot-incident.json"
const maxBytes = 2048

type Platform string

const (
	Native        Platform = "native"
	HomeAssistant Platform = "home_assistant"
)

type Kind string

const (
	SelectionFailed   Kind = "selection_failed"
	ExecFailed        Kind = "exec_failed"
	TrialInterrupted  Kind = "trial_interrupted"
	ProbationRecovery Kind = "probation_recovery"
	ProcessExit       Kind = "process_exit"
	ProcessSignal     Kind = "process_signal"
	OutOfMemory       Kind = "out_of_memory"
)

// Observation contains only allowlisted facts. NextRelease identifies the
// release the launcher selected, before there is proof it became ready.
type Observation struct {
	Schema      int       `json:"schema"`
	Platform    Platform  `json:"platform"`
	Kind        Kind      `json:"kind"`
	Release     string    `json:"release,omitempty"`
	NextRelease string    `json:"next_release,omitempty"`
	ObservedAt  time.Time `json:"observed_at"`
	ExitCode    *int      `json:"exit_code,omitempty"`
	Signal      string    `json:"signal,omitempty"`
}

var validRelease = regexp.MustCompile(`^v[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(-beta\.[0-9]{1,6})?$`)

var errInvalid = errors.New("invalid Core boot observation")

func ReleaseValid(tag string) bool { return validRelease.MatchString(tag) }

func SignalValid(signal string) bool {
	switch signal {
	case "ABRT", "BUS", "FPE", "ILL", "SEGV", "SYS", "TRAP":
		return true
	default:
		return false
	}
}

func (o Observation) validate() error {
	if o.Schema != 1 || o.ObservedAt.IsZero() {
		return errInvalid
	}
	if o.Release != "" && !ReleaseValid(o.Release) ||
		o.NextRelease != "" && (!ReleaseValid(o.NextRelease) || o.NextRelease == o.Release) {
		return errInvalid
	}
	hasExit := o.ExitCode != nil
	hasSignal := o.Signal != ""
	if o.Platform == HomeAssistant {
		if o.Kind != ProcessExit || o.Release == "" || o.NextRelease != "" ||
			!hasExit || hasSignal || *o.ExitCode < 1 || *o.ExitCode > 125 {
			return errInvalid
		}
		return nil
	}
	if o.Platform != Native {
		return errInvalid
	}
	switch o.Kind {
	case SelectionFailed:
		if (o.NextRelease != "" && o.Release == "") || hasExit || hasSignal {
			return errInvalid
		}
	case ExecFailed, TrialInterrupted:
		if o.Release == "" || hasExit || hasSignal {
			return errInvalid
		}
	case ProbationRecovery:
		if o.Release == "" || o.NextRelease == "" || hasExit || hasSignal {
			return errInvalid
		}
	case ProcessExit:
		if o.Release == "" || !hasExit || hasSignal || *o.ExitCode < 1 || *o.ExitCode > 255 {
			return errInvalid
		}
	case ProcessSignal:
		if o.Release == "" || hasExit || !SignalValid(o.Signal) {
			return errInvalid
		}
	case OutOfMemory:
		if o.Release == "" || hasExit || hasSignal {
			return errInvalid
		}
	default:
		return errInvalid
	}
	return nil
}

// Load reads the bounded structured observation from a private install root.
// The caller decides when and how to show it. This package never sends it.
func Load(root string) (Observation, error) {
	directory, err := os.OpenRoot(root)
	if err != nil {
		return Observation{}, err
	}
	defer directory.Close()
	file, err := directory.OpenFile(Filename, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Observation{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Observation{}, err
	}
	if !info.Mode().IsRegular() {
		return Observation{}, errInvalid
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return Observation{}, err
	}
	if len(data) > maxBytes {
		return Observation{}, errInvalid
	}
	var observation Observation
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&observation); err != nil {
		return Observation{}, errInvalid
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Observation{}, errInvalid
	}
	if err := observation.validate(); err != nil {
		return Observation{}, err
	}
	return observation, nil
}

// Record atomically replaces the last observation with a private file.
func Record(root string, observation Observation) error {
	observation.Schema = 1
	observation.ObservedAt = observation.ObservedAt.UTC().Truncate(time.Second)
	if err := observation.validate(); err != nil {
		return err
	}
	file, err := os.CreateTemp(root, ".boot-incident-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := json.NewEncoder(file).Encode(observation); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(root, Filename)); err != nil {
		return err
	}
	dir, err := os.Open(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
