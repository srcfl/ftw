package main

import (
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/diskcheck"
	"github.com/srcfl/ftw/go/internal/state"
)

// A card that refuses writes makes /api/health degraded. The assistant's
// health.get must say so too, and what the owner should do.
func TestHealthTellsTheAssistantOfAFailingCard(t *testing.T) {
	since := time.Now().Add(-3 * time.Minute).UnixMilli()
	writer := state.HistoryWriterStatus{LastError: "disk I/O error (4618)", FailingSinceMS: since}
	ok := diskcheck.Report{Status: diskcheck.StatusOK}
	got := storageHealth(func() state.HistoryWriterStatus { return writer }, func() diskcheck.Report { return ok })()
	if got == nil || got.State != appproto.StorageFailing || got.SinceMs != since {
		t.Fatalf("a failing card: %+v", got)
	}
	for _, words := range []string{"cannot save new readings", "Control keeps running", "replace the card", "backup"} {
		if !strings.Contains(got.Says+" "+got.Do, words) {
			t.Errorf("%q is not in %q %q", words, got.Says, got.Do)
		}
	}
	if strings.Contains(got.Says+got.Do, "4618") {
		t.Errorf("the owner's words carry SQLite's code: %+v", got)
	}

	damaged := diskcheck.Report{Status: diskcheck.StatusDamaged, CheckedAtMs: since, Summary: "The database history.db is damaged."}
	got = storageHealth(func() state.HistoryWriterStatus { return state.HistoryWriterStatus{} }, func() diskcheck.Report { return damaged })()
	if got == nil || got.State != appproto.StorageDamaged || !strings.Contains(got.Says, "history.db is damaged") {
		t.Fatalf("a damaged disk: %+v", got)
	}

	if got := storageHealth(func() state.HistoryWriterStatus { return state.HistoryWriterStatus{} }, func() diskcheck.Report { return ok })(); got != nil {
		t.Fatalf("a healthy card: %+v", got)
	}
}
