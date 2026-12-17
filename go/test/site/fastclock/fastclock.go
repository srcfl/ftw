// Package fastclock makes a Go build whose clock runs several times as fast.
//
// It writes changed copies of the few runtime files that read the clock and
// that sleep, and an overlay file for go build's -overlay flag that puts them
// in place of the toolchain's. Every time.Now, timer, deadline and ticker in
// the program then runs on the fast clock, and no line of the program
// changes. Programs built with the same overlay agree on the time.
//
// The site test builds FTW, the simulated house and itself this way. What
// takes real time still does: the network, the disk, and Energyplan's worker,
// which is not Go and gets a smaller share of each second.
package fastclock

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Today is the overlay for a clock at speed times the real one that left it
// at midnight UTC, for the Go that builds the module in src. It stays in the
// user's cache: one epoch a day lets a day's builds share Go's build cache.
func Today(src string, speed int) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	day := time.Now().UTC().Truncate(24 * time.Hour)
	return Overlay(filepath.Join(cache, "ftw-site"), src, speed, day)
}

// change replaces old, which must stand exactly once in the file.
type change struct{ old, new string }

// Overlay writes the files for the Go that builds the module in src, in a
// directory of their own under dir, and returns the overlay file's path. The
// fast clock leaves the real one at epoch. Equal arguments give equal files,
// so Go's build cache keeps the programs built with them.
func Overlay(dir, src string, speed int, epoch time.Time) (string, error) {
	if speed < 2 || speed > 100 {
		return "", fmt.Errorf("speed %d: want 2-100", speed)
	}
	// Asked in src: its go.mod may choose another toolchain, and an overlay
	// for the wrong one changes nothing and says nothing.
	cmd := exec.Command("go", "env", "GOROOT", "GOOS", "GOARCH", "GOVERSION")
	cmd.Dir = src
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go env: %w", err)
	}
	env := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(env) != 4 {
		return "", fmt.Errorf("go env: %q", out)
	}
	goos, arch := env[1], env[2]
	if goos != "linux" || (arch != "amd64" && arch != "arm64") {
		return "", fmt.Errorf("the fast clock knows linux/amd64 and linux/arm64, not %s/%s", goos, arch)
	}
	dir = filepath.Join(dir, fmt.Sprintf("clock-%d-%d-%s-%s", speed, epoch.Unix(), env[3], arch))
	return write(dir, filepath.Join(env[0], "src", "runtime"), arch, speed, epoch)
}

func write(dir, runtime, arch string, speed int, epoch time.Time) (string, error) {
	files := map[string][]change{
		"time_nofake.go": {
			{"var faketime int64\n", fmt.Sprintf("var faketime int64\n\nconst (\n\tfastSpeed = %d\n\tfastEpoch = %d\n)\n", speed, epoch.UnixNano())},
			{"\treturn nanotime1()\n", "\treturn nanotime1() * fastSpeed\n"},
		},
		"timestub.go": {
			{"\tsec, nsec = walltime()\n\treturn sec, nsec, nanotime()\n", `	sec, nsec = walltime()
	ns := fastEpoch + (sec*1e9+int64(nsec)-fastEpoch)*fastSpeed
	return ns / 1e9, int32(ns % 1e9), nanotime()
`},
		},
		// The two ways a thread sleeps until a timer is due.
		"os_linux.go": {
			{"\tvar ts timespec\n\tts.setNsec(ns)\n\tfutex(", "\tvar ts timespec\n\tts.setNsec((ns + fastSpeed - 1) / fastSpeed)\n\tfutex("},
		},
		"netpoll_epoll.go": {
			{"\tvar waitms int32\n", "\tvar waitms int32\n\tif delay > 0 {\n\t\tdelay = (delay + fastSpeed - 1) / fastSpeed\n\t}\n"},
		},
	}
	replace := map[string]string{}
	if arch == "amd64" {
		// time.now is assembly here. Keep it under another name and let
		// timestub.go, which other platforms use, call it.
		files["time_linux_amd64.s"] = []change{{"TEXT time·now<ABIInternal>(SB)", "TEXT ·fastRealNow<ABIInternal>(SB)"}}
		files["timestub.go"] = append(files["timestub.go"],
			change{" && !(linux && amd64)", ""})
		replace[filepath.Join(runtime, "timeasm.go")] = "" // time_now's other declaration
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for name, changes := range files {
		path := filepath.Join(runtime, name)
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		s := string(b)
		for _, c := range changes {
			if n := strings.Count(s, c.old); n != 1 {
				return "", fmt.Errorf("%s holds %q %d times, want once: this Go's runtime differs from the one fastclock knows", path, c.old, n)
			}
			s = strings.Replace(s, c.old, c.new, 1)
		}
		if name == "timestub.go" && arch == "amd64" {
			s += `
func fastRealNow() (sec int64, nsec int32, mono int64)

func walltime() (sec int64, nsec int32) {
	sec, nsec, _ = fastRealNow()
	return
}
`
		}
		to := filepath.Join(dir, name)
		if err := replaceFile(to, []byte(s)); err != nil {
			return "", err
		}
		replace[path] = to
	}
	b, err := json.MarshalIndent(map[string]any{"Replace": replace}, "", "  ")
	if err != nil {
		return "", err
	}
	overlay := filepath.Join(dir, "overlay.json")
	return overlay, replaceFile(overlay, b)
}

// replaceFile writes path in one step: another build may be reading it.
func replaceFile(path string, b []byte) error {
	tmp := fmt.Sprintf("%s.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
