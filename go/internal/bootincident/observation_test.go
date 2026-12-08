package bootincident

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecordKeepsOnePrivateTypedObservation(t *testing.T) {
	root := t.TempDir()
	exit := 2
	now := time.Date(2026, 12, 8, 15, 2, 1, 9999, time.FixedZone("Test", 3600))
	observation := Observation{Platform: Native, Kind: ProcessExit, Release: "v0.182.0-beta.1", ObservedAt: now, ExitCode: &exit}
	if err := Record(root, observation); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, Filename))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("receipt mode %v", info.Mode().Perm())
	}
	got, err := Load(root)
	if err != nil || got.Schema != 1 || got.Kind != ProcessExit || got.Release != observation.Release ||
		!got.ObservedAt.Equal(now.Truncate(time.Second)) || got.ExitCode == nil || *got.ExitCode != 2 {
		t.Fatalf("observation %#v, error %v", got, err)
	}
	observation.Platform = HomeAssistant
	observation.NextRelease = "v0.181.0"
	if err := Record(root, observation); err == nil {
		t.Fatal("accepted a Home Assistant recovery claim")
	}
	next, err := Load(root)
	if err != nil || next.Platform != Native {
		t.Fatalf("invalid input replaced the previous observation: %#v %v", next, err)
	}
}

func TestLoadRejectsUnknownFieldsAndLargeFiles(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, Filename)
	for _, input := range []string{
		`{"schema":1,"platform":"native","kind":"exec_failed","release":"v0.1.0","observed_at":"2026-12-08T15:00:00Z","logs":"secret"}`,
		strings.Repeat("x", maxBytes+1),
		`{"schema":1,"platform":"native","kind":"exec_failed","release":"/private/path","observed_at":"2026-12-08T15:00:00Z"}`,
	} {
		if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(root); err == nil {
			t.Fatal("accepted an invalid observation")
		}
	}
}
