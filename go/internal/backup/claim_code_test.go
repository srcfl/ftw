package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

// The claim code proves on the home network that the box is its owner's
// (ADR 0014). A backup keeps applink.json, with its Noise key and rows, but
// not the code.
func TestBackupKeepsApplinkWithoutTheClaimCode(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dataDir, "state.db")
	st, err := state.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	writeTestFile(t, filepath.Join(dataDir, "config.yaml"), "site:\n  name: claim\n")
	const code = "7K2PQ9XM4D"
	writeTestFile(t, filepath.Join(dataDir, "applink.json"),
		`{"noiseSecret":"secret","authorisedApps":[{"key":"k"}],"claim":{"code":"`+code+`","fromBox":true,"owned":true}}`)
	// A save cut short left its temp file, code and all.
	writeTestFile(t, filepath.Join(dataDir, "applink.json.tmp"), `{"claim":{"code":"`+code+`"}}`)

	info, err := Create(context.Background(), CreateOptions{
		State: st, StatePath: statePath, DataDir: dataDir,
		OutputDir: filepath.Join(dataDir, "backups"), Now: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range archiveEntries(t, info.Path) {
		if strings.HasSuffix(name, "applink.json.tmp") {
			t.Fatalf("the backup holds %s", name)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreContents(info.Path, dataDir, time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "applink.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), code) {
		t.Fatalf("restored applink.json holds the claim code: %s", raw)
	}
	var doc struct {
		NoiseSecret string `json:"noiseSecret"`
		Apps        []any  `json:"authorisedApps"`
		Claim       map[string]any
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.NoiseSecret != "secret" || len(doc.Apps) != 1 || doc.Claim["owned"] != true || doc.Claim["fromBox"] != true {
		t.Fatalf("restored applink.json lost more than the code: %s", raw)
	}
}

func TestBackupLeavesOutAnApplinkItCannotRead(t *testing.T) {
	stage := t.TempDir()
	src := filepath.Join(t.TempDir(), "applink.json")
	writeTestFile(t, src, "not json")
	other := filepath.Join(t.TempDir(), "config.yaml")
	writeTestFile(t, other, "x")
	out, err := stageWithoutClaimCode([]sourceEntry{
		{archivePath: "data/applink.json", sourcePath: src},
		{archivePath: "data/config.yaml", sourcePath: other},
	}, stage)
	if err != nil || len(out) != 1 || out[0].archivePath != "data/config.yaml" {
		t.Fatalf("staged %+v, %v", out, err)
	}
}

// archiveEntries lists the names in a backup archive.
func archiveEntries(t *testing.T, archive string) []string {
	t.Helper()
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var names []string
	tr := tar.NewReader(zr)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return names
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, header.Name)
	}
}
