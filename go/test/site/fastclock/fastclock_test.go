package fastclock

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The program sleeps, waits for a deadline and counts ticks: 6 s on its own
// clock. It prints its start and end.
const program = `package main

import (
	"context"
	"fmt"
	"time"
)

func main() {
	start := time.Now()
	time.Sleep(2 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	<-ctx.Done()
	tick := time.NewTicker(100 * time.Millisecond)
	for range 20 {
		<-tick.C
	}
	end := time.Now()
	fmt.Println(start.UnixMilli(), end.UnixMilli(), end.Sub(start).Milliseconds())
}
`

func TestProgramRunsOnTheFastClock(t *testing.T) {
	if os.Getenv("FTW_FASTCLOCK") == "" {
		t.Skip("builds the standard library again; set FTW_FASTCLOCK=1")
	}
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Skip("the fast clock is for Linux")
	}
	const speed = 5
	dir := t.TempDir()
	epoch := time.Now().Add(-time.Hour)
	overlay, err := Overlay(dir, ".", speed, epoch)
	if err != nil {
		t.Fatal(err)
	}
	src, bin := filepath.Join(dir, "main.go"), filepath.Join(dir, "prog")
	if err := os.WriteFile(src, []byte(program), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-overlay", overlay, "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	before := time.Now()
	out, err := exec.Command(bin).Output()
	took := time.Since(before)
	if err != nil {
		t.Fatal(err)
	}
	var ms [3]int64
	for i, f := range strings.Fields(string(out)) {
		if ms[i], err = strconv.ParseInt(f, 10, 64); err != nil {
			t.Fatal(err)
		}
	}
	if ms[2] < 5900 || ms[2] > 8000 {
		t.Errorf("the program counted %d ms, want about 6000", ms[2])
	}
	if d := ms[1] - ms[0] - ms[2]; d < -50 || d > 50 {
		t.Errorf("its wall clock and its timers differ by %d ms", d)
	}
	if took > 3*time.Second {
		t.Errorf("it took %v, want about 6 s / %d", took, speed)
	}
	// An hour after epoch the fast clock shows five.
	if ahead := time.UnixMilli(ms[0]).Sub(before); ahead < 4*time.Hour-time.Minute || ahead > 4*time.Hour+time.Minute {
		t.Errorf("the fast clock is %v ahead, want about 4h", ahead)
	}
}

// The runtime of the Go that runs this test is one fastclock knows.
func TestThisRuntimeIsKnown(t *testing.T) {
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		if _, err := write(t.TempDir(), filepath.Join(strings.TrimSpace(string(root)), "src", "runtime"), arch, 5, time.Now()); err != nil {
			t.Error(err)
		}
	}
}

func TestUnknownRuntimeIsRefused(t *testing.T) {
	rt := t.TempDir()
	for _, f := range []string{"time_nofake.go", "timestub.go", "os_linux.go", "netpoll_epoll.go"} {
		if err := os.WriteFile(filepath.Join(rt, f), []byte("package runtime\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := write(t.TempDir(), rt, "arm64", 5, time.Now()); err == nil || !strings.Contains(err.Error(), "this Go's runtime differs") {
		t.Errorf("got %v, want a refusal", err)
	}
}
