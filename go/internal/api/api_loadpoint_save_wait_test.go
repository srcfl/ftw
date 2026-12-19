package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
)

// slowSyncStore commits after a sync stall, as a Pi's SD card often does.
type slowSyncStore struct{ stall time.Duration }

func (slowSyncStore) LoadConfig(string) (string, bool) { return "", false }
func (slowSyncStore) SaveConfig(string, string) error  { return nil }
func (s slowSyncStore) Flush(ctx context.Context) error {
	select {
	case <-time.After(s.stall):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A Charge now whose commit takes 3 s is saved; the owner must not be told
// otherwise. The wait used to end after 2 s with a 503.
func TestLoadpointSaveWaitOutlastsSlowSync(t *testing.T) {
	mgr := loadpoint.NewManager()
	mgr.SetSessionStore(slowSyncStore{stall: 3 * time.Second})
	srv := &Server{deps: &Deps{Loadpoints: mgr}}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/loadpoints/garage/manual_hold", nil)
	if !srv.waitForLoadpointSave(rr, req) {
		t.Fatalf("a commit that took 3 s was reported unsaved: %d %s", rr.Code, rr.Body.String())
	}
}

// A store that never commits still gets an answer, within the wait.
func TestLoadpointSaveWaitReportsStuckStorage(t *testing.T) {
	mgr := loadpoint.NewManager()
	mgr.SetSessionStore(slowSyncStore{stall: time.Hour})
	srv := &Server{deps: &Deps{Loadpoints: mgr}}
	rr := httptest.NewRecorder()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/loadpoints/garage/manual_hold", nil).WithContext(ctx)
	if srv.waitForLoadpointSave(rr, req) || rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("stuck storage: got %d %s, want 503", rr.Code, rr.Body.String())
	}
}
