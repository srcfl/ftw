// Package diskcheck looks for damage on the disk FTW runs from.
//
// A worn SD card can return other data than was written without any error. The
// box then keeps running from memory, the kernel logs nothing, and the owner
// finds out when a command or a restart fails. Each night this package reads
// what can be checked against something: the databases, FTW's own files
// against their release's checksums, the system's files against their
// packages' checksums, and what the kernel itself knows of disk errors.
//
// It only reads. It repairs nothing and changes no control.
package diskcheck

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

const (
	// firstCheckDelay leaves the start to control. A restart empties the
	// page cache, so this check also reads what the last one may have seen
	// only from memory.
	firstCheckDelay = 5 * time.Minute
	// nightHour and nightMinute are on the household's clock.
	nightHour, nightMinute = 3, 30
)

// Report states.
const (
	StatusPending = "pending" // not checked since Core started
	StatusOK      = "ok"
	StatusDamaged = "damaged"
)

// Problem kinds.
const (
	KindDatabase    = "database"
	KindReleaseFile = "release_files"
	KindSystemFile  = "system_files"
	KindFileSystem  = "file_system"
	KindIOError     = "io_errors"
)

// Problem is one thing found wrong.
type Problem struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	// Files names the damaged files, at most maxNamedFiles of them.
	Files []string `json:"files,omitempty"`

	// keys tell a new finding from one the last check already had.
	keys []string
}

// Report is the last finished check.
type Report struct {
	Status      string `json:"status"`
	CheckedAtMs int64  `json:"checked_at_ms,omitempty"`
	// Summary says what is wrong and what to do, in words for the owner.
	Summary      string    `json:"summary,omitempty"`
	Problems     []Problem `json:"problems,omitempty"`
	FilesChecked int       `json:"files_checked,omitempty"`
	// NotChecked says what this box gave no way to check, so "ok" never
	// claims more than was read.
	NotChecked []string `json:"not_checked,omitempty"`
}

// Checker runs the checks. Set the fields before Run.
type Checker struct {
	// ReleaseDir holds the running release and its ReleaseList.
	ReleaseDir string
	// DataDir holds the databases.
	DataDir string
	// Databases checks Core's databases.
	Databases func(context.Context) []state.DatabaseCheck
	// OnDamage is called when a check finds damage the one before it did
	// not have.
	OnDamage func(Report)

	// checks replaces the standard ones in tests.
	checks []func(context.Context) result

	mu     sync.Mutex
	report Report
	known  map[string]bool
	kernel kernelLog
}

// Report returns the last finished check.
func (c *Checker) Report() Report {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.report.Status == "" {
		return Report{Status: StatusPending}
	}
	return c.report
}

// Run checks soon after start and then every night until ctx ends.
func (c *Checker) Run(ctx context.Context) {
	wait := firstCheckDelay
	for sleep(ctx, wait) == nil {
		c.Check(ctx)
		wait = untilNight(time.Now())
	}
}

// untilNight is the time left to the next night's check.
func untilNight(now time.Time) time.Duration {
	next := time.Date(now.Year(), now.Month(), now.Day(), nightHour, nightMinute, 0, 0, now.Location())
	if !next.After(now) {
		next = time.Date(now.Year(), now.Month(), now.Day()+1, nightHour, nightMinute, 0, 0, now.Location())
	}
	return next.Sub(now)
}

// Check runs every check once and keeps the result. A check that ctx cuts
// short keeps the report before it.
func (c *Checker) Check(ctx context.Context) {
	start := time.Now()
	checks := c.checks
	if checks == nil {
		checks = []func(context.Context) result{
			c.checkDatabases,
			func(ctx context.Context) result { return checkReleaseFiles(ctx, c.ReleaseDir) },
			func(ctx context.Context) result { return checkSystemFiles(ctx, "/") },
			func(context.Context) result { return c.kernel.check("/", c.DataDir, c.ReleaseDir) },
		}
	}
	var report Report
	inBackground(func() {
		for _, check := range checks {
			if ctx.Err() == nil {
				report.add(check(ctx))
			}
		}
	})
	if ctx.Err() != nil {
		return
	}
	report.CheckedAtMs = time.Now().UnixMilli()
	report.Status = StatusOK
	if len(report.Problems) > 0 {
		report.Status = StatusDamaged
		report.Summary = summarize(report.Problems)
	}

	known, fresh := map[string]bool{}, false
	c.mu.Lock()
	for _, p := range report.Problems {
		for _, key := range p.keys {
			known[p.Kind+"|"+key] = true
			fresh = fresh || !c.known[p.Kind+"|"+key]
		}
	}
	c.known, c.report = known, report
	c.mu.Unlock()

	took := time.Since(start).Round(time.Second)
	if report.Status == StatusOK {
		slog.Info("disk check passed", "files", report.FilesChecked, "not_checked", report.NotChecked, "took", took)
		return
	}
	slog.Error("disk check found damage", "problems", report.Summary, "files", report.FilesChecked, "took", took)
	if fresh && c.OnDamage != nil {
		c.OnDamage(report)
	}
}

// result is one check's part of the report.
type result struct {
	problems   []Problem
	files      int
	notChecked []string
}

func (r *Report) add(part result) {
	r.Problems = append(r.Problems, part.problems...)
	r.FilesChecked += part.files
	r.NotChecked = append(r.NotChecked, part.notChecked...)
}

func summarize(problems []Problem) string {
	details := make([]string, 0, len(problems))
	for _, p := range problems {
		details = append(details, p.Detail)
	}
	return strings.Join(details, " ") +
		" Copy a full backup to another disk, and plan to replace the card or disk."
}

func (c *Checker) checkDatabases(ctx context.Context) result {
	var out result
	if c.Databases == nil {
		return out
	}
	for _, db := range c.Databases(ctx) {
		switch {
		case db.Damage != "":
			out.problems = append(out.problems, Problem{Kind: KindDatabase, keys: []string{db.Name},
				Detail: fmt.Sprintf("The database %s is damaged: %s.", db.Name, strings.TrimRight(db.Damage, "."))})
		case db.Err != nil:
			out.notChecked = append(out.notChecked, fmt.Sprintf("%s: %v", db.Name, db.Err))
		}
	}
	return out
}

// inBackground runs fn on a thread of its own that waits for everyone else's
// work and disk requests. On an SD card, Core's history commits otherwise
// miss their deadlines behind a check that reads gigabytes.
func inBackground(fn func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Never unlocked, so the thread and its priority end with fn.
		runtime.LockOSThread()
		yieldToOthers()
		fn()
	}()
	<-done
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
