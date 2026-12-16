package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

func TestInspectCanceledContextDoesNotParseArchive(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "interrupted.ftwbak")
	// A canceled inspection must stop before reading even an incomplete
	// archive. Otherwise its full verification runs without the caller.
	if err := os.WriteFile(archive, []byte("incomplete archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := Inspect(ctx, archive)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled inspection parsed the archive: %v", err)
	}
}

func TestBackupMutexWaitCanBeCancelled(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "state.db")
	s, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var mu sync.Mutex
	mu.Lock()
	defer mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	waiting := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := Create(ctx, CreateOptions{State: s, StatePath: path, DataDir: root, OutputDir: filepath.Join(root, "backups"), Maintenance: &mu, Progress: func(p state.BackupProgress) {
			if p.Phase == "waiting_for_maintenance" {
				close(waiting)
			}
		}})
		done <- err
	}()
	<-waiting
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled backup still owns operation locks")
	}
}

func TestBackupVerificationCancellationDoesNotPublish(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "state.db")
	s, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	output := filepath.Join(root, "backups")
	_, err = Create(ctx, CreateOptions{State: s, StatePath: path, DataDir: root, OutputDir: output, Progress: func(p state.BackupProgress) {
		if p.Phase == "verifying_archive" {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("verification ignored cancellation: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(output, "*.ftwbak"))
	if err != nil || len(files) != 0 {
		t.Fatalf("published cancelled backup: %v %v", files, err)
	}
}

// publishedContext ends the moment an archive has its final name.
type publishedContext struct {
	context.Context
	output string
}

func (c publishedContext) Err() error {
	if files, _ := filepath.Glob(filepath.Join(c.output, "*.ftwbak")); len(files) > 0 {
		return context.Canceled
	}
	return c.Context.Err()
}

// The schedule never deletes an archive whose backup it recorded as failed,
// so a failed backup must leave none.
func TestFailedBackupLeavesNoArchive(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "state.db")
	s, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	archives := func(output string) []string {
		files, err := filepath.Glob(filepath.Join(output, "*.ftwbak"))
		if err != nil {
			t.Fatal(err)
		}
		return files
	}

	t.Run("stopped once the archive is in place", func(t *testing.T) {
		output := t.TempDir()
		info, err := Create(publishedContext{context.Background(), output}, CreateOptions{
			State: s, StatePath: path, DataDir: root, OutputDir: output,
		})
		if err != nil {
			t.Fatalf("a finished backup reported %v and left %v", err, archives(output))
		}
		if sum, err := hashFile(context.Background(), info.Path); err != nil || sum != info.SHA256 {
			t.Fatalf("SHA256 %s, want %s (%v)", info.SHA256, sum, err)
		}
	})

	t.Run("directory not synced", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs a directory that this user may write but not read")
		}
		output := t.TempDir()
		t.Cleanup(func() { _ = os.Chmod(output, 0o700) })
		_, err := Create(context.Background(), CreateOptions{
			State: s, StatePath: path, DataDir: root, OutputDir: output,
			Progress: func(p state.BackupProgress) {
				if p.Phase == "verifying_archive" {
					_ = os.Chmod(output, 0o300)
				}
			},
		})
		if chmodErr := os.Chmod(output, 0o700); chmodErr != nil {
			t.Fatal(chmodErr)
		}
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("err = %v, want the failed directory sync", err)
		}
		if files := archives(output); len(files) != 0 {
			t.Fatalf("a failed backup left %v", files)
		}
	})
}
