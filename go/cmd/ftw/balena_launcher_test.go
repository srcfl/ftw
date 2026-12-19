package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// composeFile is what these tests read of a compose file.
type composeFile struct {
	Services map[string]struct {
		Entrypoint any      `yaml:"entrypoint"`
		Volumes    []string `yaml:"volumes"`
	} `yaml:"services"`
	Volumes map[string]any `yaml:"volumes"`
}

func readRepoFile(t *testing.T, parts ...string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(append([]string{"..", "..", ".."}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A balena box once started Core from its image, so it could not update
// itself and took every release from a fleet deploy. It now starts as Docker
// and a native install do: the image's ftw-launcher runs Core from release
// slots at /opt/ftw, kept in a volume. Neither compose file may take that
// away again.
func TestBalenaStartsCoreThroughTheLauncherAsDockerDoes(t *testing.T) {
	for _, path := range [][]string{
		{"deploy", "balena", "docker-compose.yml"},
		{"deploy", "docker", "compose.yaml"},
	} {
		name := filepath.Join(path...)
		var compose composeFile
		if err := yaml.Unmarshal(readRepoFile(t, path...), &compose); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ftw, ok := compose.Services["ftw"]
		if !ok {
			t.Fatalf("%s has no ftw service", name)
		}
		if ftw.Entrypoint != nil {
			t.Errorf("%s replaces the image's ftw-launcher with %v", name, ftw.Entrypoint)
		}
		if !slices.Contains(ftw.Volumes, "releases:/opt/ftw") {
			t.Errorf("%s keeps no release slots at /opt/ftw: %v", name, ftw.Volumes)
		}
		if _, ok := compose.Volumes["releases"]; !ok {
			t.Errorf("%s declares no releases volume", name)
		}
	}

	// Both build the one Dockerfile, whose launcher keeps its slots there.
	if link, err := os.Readlink(filepath.Join("..", "..", "..", "deploy", "balena", "ftw", "Dockerfile")); err != nil || link != "../../docker/Dockerfile" {
		t.Fatalf("balena builds its own Dockerfile (%q, %v), not deploy/docker's", link, err)
	}
	var entrypoint []string
	lines := bufio.NewScanner(strings.NewReader(string(readRepoFile(t, "deploy", "docker", "Dockerfile"))))
	for lines.Scan() {
		if rest, ok := strings.CutPrefix(lines.Text(), "ENTRYPOINT "); ok {
			if err := json.Unmarshal([]byte(rest), &entrypoint); err != nil {
				t.Fatalf("ENTRYPOINT is not an exec list: %v", err)
			}
		}
	}
	root := slices.Index(entrypoint, "-root")
	if len(entrypoint) == 0 || entrypoint[0] != "/app/ftw-launcher" || root < 0 || root+1 >= len(entrypoint) ||
		entrypoint[root+1] != "/opt/ftw" || entrypoint[len(entrypoint)-1] != "run" {
		t.Fatalf("the image does not start ftw-launcher on /opt/ftw: %q", entrypoint)
	}
}
