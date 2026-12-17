package state

import (
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// A power cut may leave any part of the record being written, and the space
// after it still has records of earlier commits. Every record synced before it
// comes back, in order, and nothing else does.
func TestHistoryJournalGivesBackWhatWasSynced(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	path := filepath.Join(t.TempDir(), "history.journal")
	j := historyJournal{path: path}
	var synced [][]byte
	for i := range 300 {
		if i == 0 || r.Intn(8) == 0 { // a commit to history.db starts it over
			j.start(uuid.New())
			synced = nil
		}
		if err := j.open(); err != nil {
			t.Fatal(err)
		}
		record := make([]byte, 1+r.Intn(5000))
		r.Read(record)
		before, _ := os.ReadFile(path)
		n, err := j.append(record)
		if err != nil {
			t.Fatal(err)
		}
		whole, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		// The same write, cut off somewhere.
		cut := int(j.size) + r.Intn(int(n))
		torn := append(bytes.Clone(whole[:cut]), before[min(cut, len(before)):]...)
		if err := os.WriteFile(path, torn, 0o600); err != nil {
			t.Fatal(err)
		}
		if id, records, _, err := readJournal(path); err != nil || len(synced) > 0 && id != j.id || id == j.id && !sameRecords(records, synced) {
			t.Fatalf("cut at %d of %d: %d records, want %d: %v", cut, len(whole), len(records), len(synced), err)
		}

		if err := os.WriteFile(path, whole, 0o600); err != nil {
			t.Fatal(err)
		}
		j.size += n
		synced = append(synced, record)
		if id, records, size, err := readJournal(path); err != nil || id != j.id || size != j.size || !sameRecords(records, synced) {
			t.Fatalf("%d records, want %d; next at %d, want %d: %v", len(records), len(synced), size, j.size, err)
		}
	}
	if err := j.close(); err != nil {
		t.Fatal(err)
	}
}

func sameRecords(a, b [][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}
