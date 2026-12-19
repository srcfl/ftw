package api

import (
	"testing"

	"github.com/srcfl/ftw/go/internal/state"
)

// The bell shows a card that refuses writes for as long as it does.
func TestTheBellShowsAFailingCard(t *testing.T) {
	if _, ok := cardFaultRow(state.HistoryWriterStatus{}); ok {
		t.Fatal("a row for a card that works")
	}
	row, ok := cardFaultRow(state.HistoryWriterStatus{LastError: "disk I/O error (4618)", FailingSinceMS: 1234})
	if !ok || row.Status != "ongoing" || row.TsMs != 1234 || row.Title != "FTW cannot save new readings" {
		t.Fatalf("%+v", row)
	}
}
