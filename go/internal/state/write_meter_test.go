package state

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"os"
	"testing"
)

// writeMeter counts what SQLite writes to one database file: the frames it
// adds to the WAL, the pages a checkpoint copies back, and the flushes both
// need. It reads the WAL and its index (-shm), so it must look after every
// transaction, before the next one can start the WAL over.
type writeMeter struct {
	path string
	full bool // synchronous=FULL flushes each commit

	salt         uint32
	frames, back uint32

	Frames      int64 // pages written to the WAL
	Checkpoints int64 // runs that copied pages back
	Pages       int64 // pages they copied
	Commits     int64
	Flushes     int64
	byPage      map[uint32]int64
}

const (
	walHeader = 32
	walFrame  = 24
	dbPage    = 4096
)

func newWriteMeter(t testing.TB, path string, full bool) *writeMeter {
	t.Helper()
	m := &writeMeter{path: path, full: full, byPage: map[uint32]int64{}}
	m.look(t)
	m.Frames, m.Checkpoints, m.Pages, m.Commits, m.Flushes = 0, 0, 0, 0, 0
	m.byPage = map[uint32]int64{}
	return m
}

func (m *writeMeter) look(t testing.TB) {
	t.Helper()
	shm, err := os.Open(m.path + "-shm")
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	defer shm.Close()
	var head [136]byte
	if _, err := shm.ReadAt(head[:], 0); err != nil {
		t.Fatal(err)
	}
	u := func(at int) uint32 { return binary.NativeEndian.Uint32(head[at:]) }
	last, salt, back := u(16), u(32), u(96)
	if salt != m.salt || last < m.frames {
		if m.salt != 0 {
			m.Flushes++ // the header of a WAL that starts over
		}
		m.salt, m.frames, m.back = salt, 0, 0
	}
	if last == m.frames && back <= m.back {
		return
	}
	wal, err := os.Open(m.path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	defer wal.Close()
	var frame [8]byte
	page := func(n uint32) (pgno uint32, commit bool) {
		if _, err := wal.ReadAt(frame[:], walHeader+int64(n-1)*(walFrame+dbPage)); err != nil {
			t.Fatal(err)
		}
		return binary.BigEndian.Uint32(frame[:]), binary.BigEndian.Uint32(frame[4:]) != 0
	}
	for n := m.frames + 1; n <= last; n++ {
		pgno, commit := page(n)
		m.byPage[pgno]++
		m.Frames++
		if commit {
			m.Commits++
			if m.full {
				m.Flushes++
			}
		}
	}
	m.frames = last
	if back > m.back {
		seen := map[uint32]bool{}
		for n := m.back + 1; n <= back; n++ {
			pgno, _ := page(n)
			seen[pgno] = true
		}
		m.Pages += int64(len(seen))
		m.Checkpoints++
		m.Flushes += 2 // the WAL before, the database after
		m.back = back
	}
}

func (m *writeMeter) Bytes() int64 {
	return m.Frames*(walFrame+dbPage) + m.Pages*dbPage
}

// tables maps the counted WAL pages to the table or index that owns them now.
func (m *writeMeter) tables(t testing.TB, db *sql.DB) map[string]int64 {
	t.Helper()
	rows, err := db.Query(`SELECT name,pageno,pagetype FROM dbstat`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	left := map[uint32]int64{}
	for p, n := range m.byPage {
		left[p] = n
	}
	for rows.Next() {
		var name, kind string
		var page uint32
		if err := rows.Scan(&name, &page, &kind); err != nil {
			t.Fatal(err)
		}
		if n := left[page]; n > 0 {
			if kind != "leaf" {
				name += " (" + kind + ")"
			}
			out[name] += n
			delete(left, page)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for p, n := range left {
		if p == 1 {
			out["(file header)"] += n
		} else {
			out["(free pages)"] += n
		}
	}
	return out
}
