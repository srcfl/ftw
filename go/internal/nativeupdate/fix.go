package nativeupdate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// A fix trial runs a Core built by CI from a published release plus one
// patch. It starts as a trial and never commits by itself: it runs until
// the owner keeps it, and goes back to the release before it when its
// window ends, when the owner reverts it, or when it stops for any reason,
// a crash or a reboot included. The launcher's trial rule does the last.
//
// The record lives beside slots.json, under the same lock. Slots hold the
// fix tag only while the fix runs or after the owner kept it, so a Core from
// before fix trials never reads one in a rollback.
const (
	fixFile = "fix-trial.json"

	DefaultFixMinutes = 30
	MaxFixMinutes     = 60

	// FixStartWindow is how long the owner's yes to start a fix lasts. A
	// prepared fix that has not started by then, or that waits across a
	// reboot, does not start.
	FixStartWindow = 5 * time.Minute
	// MaxFixFiles is the most files one fix may change.
	MaxFixFiles = 200

	// LauncherFeatures is the variable a launcher sets for the Core it
	// starts. LauncherFixTrials in it says the launcher reads fix tags in
	// slots. Older launchers set nothing and would refuse such slots.
	LauncherFeatures  = "FTW_NATIVE_FEATURES"
	LauncherFixTrials = "fix-trial"
)

// Fix trial states and results.
const (
	FixPrepared = "prepared"
	FixRunning  = "running"
	FixEnded    = "ended"
	FixKept     = "kept"

	FixResultKept        = "kept"
	FixResultReverted    = "reverted"
	FixResultWindowEnded = "window_ended"
	// FixResultStopped means the fix stopped before anyone ended it: a
	// crash, a restart or a reboot. The launcher then started the release
	// before it.
	FixResultStopped = "stopped"
	// FixResultNotStarted means the fix never ran: the restart did not
	// happen or the launcher refused it.
	FixResultNotStarted = "not_started"
	// FixResultFellBack means a kept fix kept stopping during its
	// probation and the launcher went back to the release before it.
	FixResultFellBack = "fell_back"
	// FixResultReplaced means a kept fix is no longer current: an update
	// or a rollback replaced it.
	FixResultReplaced = "replaced"
)

// A fix tag is the release it was built from, then -fix. and the fix id.
var fixTag = regexp.MustCompile(`^(v[0-9]+\.[0-9]+\.[0-9]+(?:-beta\.[0-9]+)?)-fix\.([0-9a-z]{6,32})$`)

// ValidFixTag accepts a fix trial tag. Channels and updates never choose
// one: ValidTag refuses it.
func ValidFixTag(tag string) bool {
	match := fixTag.FindStringSubmatch(tag)
	return match != nil && ValidTag(match[1])
}

// FixBase returns the release a fix tag was built from, or "".
func FixBase(tag string) string {
	match := fixTag.FindStringSubmatch(tag)
	if match == nil || !ValidTag(match[1]) {
		return ""
	}
	return match[1]
}

// ReleaseOf returns the release a version belongs to: the version itself,
// or the release a fix was built from. Version comparisons use it.
func ReleaseOf(version string) string {
	if base := FixBase(version); base != "" {
		return base
	}
	return version
}

// Fix is the durable record of the last fix trial on this box.
type Fix struct {
	Tag     string `json:"tag"`
	SHA256  string `json:"sha256"`
	Minutes int    `json:"minutes"`
	Base    string `json:"base"` // the release that ran before, and runs again after
	// ID, Files, PatchSHA256 and ArchiveBytes come from the build's
	// ftw-fix.json. They show the owner what the fix changes.
	ID           string    `json:"id,omitempty"`
	Files        []string  `json:"files,omitempty"`
	PatchSHA256  string    `json:"patch_sha256,omitempty"`
	ArchiveBytes int64     `json:"archive_bytes,omitempty"`
	PreparedAt   time.Time `json:"prepared_at"`
	// BootID names the boot the owner said yes in. A fix waiting across a
	// reboot does not start.
	BootID    string    `json:"boot_id,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	ReadyAt   time.Time `json:"ready_at,omitzero"`
	Until     time.Time `json:"until,omitzero"`
	State     string    `json:"state"`
	Result    string    `json:"result,omitempty"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	// KeptAt is when the owner kept the fix. It stays when the fix later
	// ends, so settings changed while it was kept stay too.
	KeptAt time.Time `json:"kept_at,omitzero"`
	// PriorFailed keeps the slots' failed release from before the trial,
	// so the trial does not hide that a release failed here.
	PriorFailed string `json:"prior_failed,omitempty"`
}

// bootID names the running boot, or "" where the system does not say.
// Tests replace it.
var bootID = func() string {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// fresh reports whether the owner's yes for a prepared fix still holds:
// the same boot, and no more than window since it was prepared.
func (fix *Fix) fresh(now time.Time, window time.Duration) bool {
	if fix.BootID != "" && fix.BootID != bootID() {
		return false
	}
	age := now.Sub(fix.PreparedAt)
	return age >= -time.Minute && age <= window
}

// ReadFix returns the last fix trial, or nil when there was none.
func (m Manager) ReadFix() (*Fix, error) {
	var fix *Fix
	err := m.locked(func() error {
		var readErr error
		fix, readErr = m.readFixLocked()
		return readErr
	})
	return fix, err
}

// PrepareFix stages an installed fix as the next start. It refuses what
// Prepare refuses, a state schema change included: the fix runs on the
// live data, and the release before it must read that data again. build
// is what InstallFix read; the record keeps what it says the fix changes.
func (m Manager) PrepareFix(tag, digest string, minutes int, build *FixBuild) error {
	if !ValidFixTag(tag) {
		return fmt.Errorf("invalid fix tag %q", tag)
	}
	if !validDigest(digest) {
		return errors.New("invalid fix SHA-256")
	}
	if minutes < 1 || minutes > MaxFixMinutes {
		return fmt.Errorf("a fix trial lasts 1 to %d minutes", MaxFixMinutes)
	}
	fixDir, err := m.ReleaseDir(tag)
	if err != nil {
		return err
	}
	return m.locked(func() error {
		state, err := m.readLocked()
		if err != nil {
			return err
		}
		if state.Trial != "" || state.Next != "" {
			return errors.New("another release is pending")
		}
		if tag == state.Current {
			return errors.New("this fix already runs here")
		}
		currentDir, err := m.ReleaseDir(state.Current)
		if err != nil {
			return err
		}
		current, err := readReceipt(currentDir, state.Current, runtime.GOARCH)
		if err != nil {
			return err
		}
		candidate, err := readReceipt(fixDir, tag, runtime.GOARCH)
		if err != nil {
			return err
		}
		if candidate.ArchiveSHA256 != digest {
			return errors.New("the installed fix does not match the requested SHA-256")
		}
		if current.StateSchema != candidate.StateSchema {
			return fmt.Errorf("the fix changes stored data (state schema %d to %d); a fix trial cannot", current.StateSchema, candidate.StateSchema)
		}
		// Record first: a start that finds the tag in slots but no record
		// refuses to run, and the launcher falls back.
		fix := Fix{Tag: tag, SHA256: digest, Minutes: minutes, Base: state.Current,
			PreparedAt: m.now(), BootID: bootID(), State: FixPrepared, PriorFailed: state.LastFailed}
		if build != nil {
			fix.ID, fix.Files, fix.PatchSHA256 = build.ID, build.Files, build.PatchSHA256
			fix.ArchiveBytes = build.Bytes[runtime.GOARCH]
		}
		if err := m.writeFixLocked(&fix); err != nil {
			return err
		}
		state.Next = tag
		return m.writeLocked(state)
	})
}

// CancelFix withdraws a fix that has not started.
func (m Manager) CancelFix(tag string) error {
	return m.locked(func() error {
		state, err := m.readLocked()
		if err != nil {
			return err
		}
		fix, err := m.readFixLocked()
		if err != nil {
			return err
		}
		if fix == nil || fix.Tag != tag || fix.State != FixPrepared || state.Next != tag || state.Trial != "" {
			return fmt.Errorf("fix %s is not waiting to start", tag)
		}
		state.Next = ""
		if err := m.writeLocked(state); err != nil {
			return err
		}
		fix.State, fix.Result, fix.EndedAt = FixEnded, FixResultNotStarted, m.now()
		return m.writeFixLocked(fix)
	})
}

// BeginFix runs in the fix's own Core when the launcher started it as a
// trial. It starts the window. The launcher already dropped a fix whose
// yes went stale; this allows for the time Core takes to start.
func (m Manager) BeginFix(tag string) (Fix, error) {
	var started Fix
	err := m.locked(func() error {
		state, err := m.readLocked()
		if err != nil {
			return err
		}
		fix, err := m.readFixLocked()
		if err != nil {
			return err
		}
		if fix == nil || fix.Tag != tag || fix.State != FixPrepared || state.Trial != tag {
			return fmt.Errorf("fix %s was not prepared for a trial", tag)
		}
		now := m.now()
		if !fix.fresh(now, FixStartWindow+2*time.Minute) {
			return fmt.Errorf("the owner's yes to try fix %s has expired", tag)
		}
		fix.State, fix.StartedAt = FixRunning, now
		fix.Until = now.Add(time.Duration(fix.Minutes) * time.Minute)
		if err := m.writeFixLocked(fix); err != nil {
			return err
		}
		started = *fix
		return nil
	})
	return started, err
}

// FixReady records that the fix finished its first control tick.
func (m Manager) FixReady(tag string) error {
	return m.locked(func() error {
		fix, err := m.readFixLocked()
		if err != nil {
			return err
		}
		if fix == nil || fix.Tag != tag || fix.State != FixRunning {
			return fmt.Errorf("fix %s is not running", tag)
		}
		if fix.ReadyAt.IsZero() {
			fix.ReadyAt = m.now()
		}
		return m.writeFixLocked(fix)
	})
}

// EndFix ends a running fix trial on purpose. The next start runs the
// release before it. The stop that follows is deliberate, so it does not
// count as a crash in that release's probation.
func (m Manager) EndFix(tag, result string) error {
	if result != FixResultReverted && result != FixResultWindowEnded {
		return fmt.Errorf("invalid fix result %q", result)
	}
	return m.locked(func() error {
		state, err := m.readLocked()
		if err != nil {
			return err
		}
		fix, err := m.readFixLocked()
		if err != nil {
			return err
		}
		if fix == nil || fix.Tag != tag || fix.State != FixRunning || state.Trial != tag {
			return fmt.Errorf("fix %s is not on trial", tag)
		}
		state.Trial = ""
		state.LastFailed = fix.PriorFailed
		if err := m.writeLocked(state); err != nil {
			return err
		}
		fix.State, fix.Result, fix.EndedAt = FixEnded, result, m.now()
		if err := m.writeFixLocked(fix); err != nil {
			return err
		}
		return m.MarkCleanExit(state.Current)
	})
}

// KeepFix commits a running fix trial: it becomes current, the release
// before it becomes previous, and the usual probation watches it. It
// writes the slots first. If the record write does not finish, the slots
// still say kept, and ReconcileFix and FixKept read them that way.
func (m Manager) KeepFix(tag string) error {
	return m.locked(func() error {
		state, err := m.readLocked()
		if err != nil {
			return err
		}
		fix, err := m.readFixLocked()
		if err != nil {
			return err
		}
		if fix == nil || fix.Tag != tag || fix.State != FixRunning || state.Trial != tag {
			return fmt.Errorf("fix %s is not on trial", tag)
		}
		if err := m.commitLocked(&state, tag); err != nil {
			return err
		}
		state.LastFailed = fix.PriorFailed
		if err := m.writeLocked(state); err != nil {
			return err
		}
		now := m.now()
		fix.State, fix.Result, fix.EndedAt, fix.KeptAt = FixKept, FixResultKept, now, now
		return m.writeFixLocked(fix)
	})
}

// FixKept reports whether the owner kept tag: the record says so, or the
// slots made it current outside a trial. The second covers a keep whose
// record write did not finish.
func (m Manager) FixKept(tag string) bool {
	kept := false
	_ = m.locked(func() error {
		fix, err := m.readFixLocked()
		if err == nil && fix != nil && fix.Tag == tag && fix.State == FixKept {
			kept = true
			return nil
		}
		state, err := m.readLocked()
		kept = err == nil && state.Current == tag && state.Trial != tag
		return nil
	})
	return kept
}

// FixOnTrial reports whether tag in the slots is a fix trial the owner
// asked for. A fix tag that is not on trial is a kept fix returning as a
// rollback or a fallback; it then commits as any release does.
func (m Manager) FixOnTrial(tag string) (bool, error) {
	onTrial := false
	err := m.locked(func() error {
		fix, err := m.readFixLocked()
		onTrial = err == nil && fix != nil && fix.Tag == tag && fix.State == FixPrepared
		return err
	})
	return onTrial, err
}

// MarkFixReverted records that the owner asked to leave a kept fix. The
// rollback that follows does the rest.
func (m Manager) MarkFixReverted(tag string) error {
	return m.locked(func() error {
		fix, err := m.readFixLocked()
		if err != nil {
			return err
		}
		if fix == nil || fix.Tag != tag || fix.State != FixKept {
			return fmt.Errorf("fix %s was not kept", tag)
		}
		fix.Result = FixResultReverted
		return m.writeFixLocked(fix)
	})
}

// ReconcileFix runs when a Core starts outside a trial. It settles a fix
// trial the launcher ended, takes the fix tag out of the failed slot, and
// removes the files of a fix that no slot names.
func (m Manager) ReconcileFix() (*Fix, error) {
	var settled *Fix
	err := m.locked(func() error {
		state, err := m.readLocked()
		if err != nil {
			return err
		}
		fix, err := m.readFixLocked()
		if err != nil || fix == nil {
			return err
		}
		live := state.Trial == fix.Tag || state.Next == fix.Tag || state.Current == fix.Tag
		changedFix, changedSlots := false, false
		now := m.now()
		switch {
		case fix.State == FixRunning && state.Current == fix.Tag && state.Trial != fix.Tag:
			// KeepFix committed the slots and stopped before the record.
			fix.State, fix.Result, fix.EndedAt, fix.KeptAt = FixKept, FixResultKept, now, now
			changedFix = true
		case (fix.State == FixPrepared || fix.State == FixRunning) && !live:
			fix.State, fix.EndedAt = FixEnded, now
			switch {
			case fix.StartedAt.IsZero():
				fix.Result = FixResultNotStarted
			case !fix.Until.IsZero() && !now.Before(fix.Until):
				fix.Result = FixResultWindowEnded
			default:
				fix.Result = FixResultStopped
			}
			changedFix = true
		case fix.State == FixKept && state.Current != fix.Tag && state.Trial != fix.Tag && state.Next != fix.Tag:
			if state.LastFailed == fix.Tag {
				fix.Result = FixResultFellBack
			} else if fix.Result == FixResultKept {
				fix.Result = FixResultReplaced
			}
			fix.State, fix.EndedAt = FixEnded, now
			changedFix = true
		}
		if fix.State == FixEnded && state.LastFailed == fix.Tag {
			state.LastFailed = fix.PriorFailed
			changedSlots = true
		}
		if changedSlots {
			if err := m.writeLocked(state); err != nil {
				return err
			}
		}
		if changedFix {
			if err := m.writeFixLocked(fix); err != nil {
				return err
			}
		}
		if fix.State == FixEnded && state.Current != fix.Tag && state.Previous != fix.Tag &&
			state.Next != fix.Tag && state.Trial != fix.Tag && ValidFixTag(fix.Tag) {
			if err := os.RemoveAll(filepath.Join(m.Root, "releases", fix.Tag)); err != nil {
				return err
			}
		}
		out := *fix
		settled = &out
		return nil
	})
	return settled, err
}

func (m Manager) readFixLocked() (*Fix, error) {
	data, err := os.ReadFile(filepath.Join(m.Root, fixFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var fix Fix
	if err := json.Unmarshal(data, &fix); err != nil {
		return nil, err
	}
	if !ValidFixTag(fix.Tag) {
		return nil, errors.New("invalid fix trial record")
	}
	return &fix, nil
}

func (m Manager) writeFixLocked(fix *Fix) error {
	data, err := json.MarshalIndent(fix, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(m.Root, fixFile, append(data, '\n'))
}
