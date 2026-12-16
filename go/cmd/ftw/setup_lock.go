package main

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"sync"
)

// supervisorUID is the account balena's supervisor takes its own update
// locks as ("nobody"). A lock file of any other owner is the service's.
const supervisorUID = 65534

// setupLock is a file that is there while a phone sets the box up
// (nearbySetupLockVar).
type setupLock struct {
	path string
	log  *slog.Logger
	mu   sync.Mutex
	held bool
}

// clearStale removes a lock this service left behind when it last ended:
// the file outlives the process, and nothing else would ever remove it. One
// the supervisor took for its own work is left alone.
func (l *setupLock) clearStale() {
	info, err := os.Stat(l.path)
	if err != nil {
		return
	}
	if uid, ok := ownerUID(info); ok && uid == supervisorUID {
		return
	}
	if err := os.Remove(l.path); err == nil {
		l.log.Info("setup lock: removed the one an earlier run left", "path", l.path)
	}
}

// hold takes the lock (on) or lets it go. Taking it fails quietly while the
// supervisor holds its own: that work is under way already, and the next
// look tries again.
func (l *setupLock) hold(on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !on {
		if l.held {
			l.held = false
			if err := os.Remove(l.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				l.log.Warn("setup lock: could not let go", "path", l.path, "err", err)
				return
			}
			l.log.Info("setup lock: the first setup is over; the computer may restart the box again")
		}
		return
	}
	if l.held {
		return
	}
	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if !errors.Is(err, fs.ErrExist) {
			l.log.Warn("setup lock: could not take it; a restart may interrupt the setup", "path", l.path, "err", err)
		}
		return
	}
	_ = file.Close()
	l.held = true
	l.log.Info("setup lock: a phone is setting the box up; the computer holds back restarts", "path", l.path)
}
