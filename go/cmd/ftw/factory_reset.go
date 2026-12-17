package main

// The factory reset: the box forgets its home and starts as it did after
// its install. Its owner, phones, agents, house password, settings, history
// and keys go, and so does its place at FTW Cloud. The release stays.
//
// A reset is two steps, so a power cut between them cannot leave half a
// home. Asked for, the box writes a marker beside its settings and ends its
// run. The next start finds the marker before it opens anything, removes
// what is in the data directory and then the marker. A start that is cut
// short finds the marker again and finishes.
//
// An owner's phone asks for it over Bluetooth (internal/nearby). On the box
// itself, an empty file of the marker's name in the data directory and a
// restart do the same.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/srcfl/ftw/go/internal/cloudlink"
)

const (
	// factoryResetMarker in the data directory says the box is to start as
	// new.
	factoryResetMarker = "factory-reset"
	// factoryResetCloudWait is how long a reset waits for FTW Cloud to say
	// it has forgotten the home. A box that is offline resets all the same,
	// and its home stays at the service until someone removes it there.
	factoryResetCloudWait = 8 * time.Second
)

// factoryResetCloud is the FTW Cloud link as a reset uses it.
type factoryResetCloud interface {
	Status() cloudlink.Status
	End(by string) error
}

// factoryReset is what a reset needs of this run.
type factoryReset struct {
	// dir is the data directory: where config.yaml lives.
	dir string
	// native says the box runs from release slots, as install.sh sets it
	// up, so dir is the box's own and nothing else's.
	native bool
	// cloud is the FTW Cloud link, or nil.
	cloud factoryResetCloud
	// restart ends this run so the box starts again.
	restart func()
	wait    time.Duration
}

// errNoFactoryReset is an install whose data directory is not known to be
// the box's alone.
var errNoFactoryReset = errors.New("a factory reset needs FTW installed with release slots, as install.sh installs it")

// request makes the reset certain and returns the step that ends this run.
// FTW Cloud is asked to forget the home first, while the box still holds the
// key that proves the home is its own.
func (f factoryReset) request(ctx context.Context, by string) (func(), error) {
	if !f.native || f.restart == nil {
		return nil, errNoFactoryReset
	}
	if err := resettableDir(f.dir); err != nil {
		return nil, err
	}
	if f.cloud != nil && f.cloud.Status().Link != "off" {
		if err := f.cloud.End(by); err != nil {
			slog.Warn("factory reset: FTW Cloud was not asked to forget the home", "err", err)
		} else if !f.awaitCloudGone(ctx) {
			slog.Warn("factory reset: FTW Cloud did not confirm that the home is gone; it may stay there")
		}
	}
	if err := writeFactoryResetMarker(f.dir, by); err != nil {
		return nil, fmt.Errorf("could not write the reset marker: %w", err)
	}
	slog.Info("audit: factory reset asked for; the box restarts as new", "by", by)
	return f.restart, nil
}

func (f factoryReset) awaitCloudGone(ctx context.Context) bool {
	wait := f.wait
	if wait <= 0 {
		wait = factoryResetCloudWait
	}
	ctx, done := context.WithTimeout(ctx, wait)
	defer done()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		if f.cloud.Status().Link == "off" {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
}

// resettableDir refuses a directory that is not a data directory of its
// own: a reset removes everything in it. A source checkout, where a
// developer's config sits beside the code, is the case this guards.
func resettableDir(dir string) error {
	clean := filepath.Clean(dir)
	if !filepath.IsAbs(clean) || clean == string(filepath.Separator) {
		return fmt.Errorf("%q is not a data directory a reset may empty", dir)
	}
	for _, sign := range []string{".git", "go.mod", "package.json", "Makefile"} {
		if _, err := os.Lstat(filepath.Join(clean, sign)); err == nil {
			return fmt.Errorf("%s holds %s: it is not a data directory a reset may empty", clean, sign)
		}
	}
	return nil
}

// writeFactoryResetMarker writes the marker so that it is on the disk
// before the run ends.
func writeFactoryResetMarker(dir, by string) error {
	path := filepath.Join(dir, factoryResetMarker)
	tmp := path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(file, "asked for by %s\n", by)
	if syncErr := file.Sync(); err == nil {
		err = syncErr
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// finishFactoryReset carries out a reset that an earlier run asked for:
// with the marker in dir, everything else in dir goes, then the marker. It
// runs before anything opens the data directory. The installer's answer to
// "Set up with your assistant?" stays, as it is the install's and not the
// home's. It reports whether the box now starts as new.
func finishFactoryReset(dir string) (bool, error) {
	marker := filepath.Join(dir, factoryResetMarker)
	if _, err := os.Lstat(marker); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := resettableDir(dir); err != nil {
		// Never empty a directory that is not the box's own. The marker
		// goes, so the refusal is said once.
		_ = os.Remove(marker)
		return false, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case factoryResetMarker, claimLinkFile:
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			// The marker stays: the next start tries again.
			return false, fmt.Errorf("removing %s: %w", entry.Name(), err)
		}
	}
	if err := syncDir(dir); err != nil {
		return false, err
	}
	if err := os.Remove(marker); err != nil {
		return false, err
	}
	return true, syncDir(dir)
}
