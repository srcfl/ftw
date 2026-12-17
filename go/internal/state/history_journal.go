package state

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"

	"github.com/google/uuid"
)

// historyJournal is the file beside history.db with what the database does not
// hold yet. A commit to the database starts it over.
//
// Its records are appended and synced, and nothing in it changes after that.
// The file keeps its size and is written again from the start, so a sync has
// no new length to save and the same few blocks are used again.
type historyJournal struct {
	path string
	file *os.File
	// id names the commit to history.db that these records follow. Records of
	// a journal that names another commit are in the database already, or
	// belong to another file.
	id   uuid.UUID
	salt uint32
	// size is where the next record goes. Zero means the header is not
	// written yet.
	size int64
}

const (
	journalMagic  = "FTWJ\x01\x00\x00\x00"
	journalHeader = int64(len(journalMagic) + 16 + 4)
	// journalKeep is how large the file may stay once its records are stored.
	journalKeep = 4 << 20
)

func (j *historyJournal) open() error {
	if j.file != nil {
		return nil
	}
	f, err := os.OpenFile(j.path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("open history journal: %w", err)
	}
	j.file = f
	return nil
}

func (j *historyJournal) close() error {
	if j.file == nil {
		return nil
	}
	err := j.file.Close()
	j.file = nil
	return err
}

func journalHead(id uuid.UUID) []byte {
	h := append([]byte(journalMagic), id[:]...)
	return binary.BigEndian.AppendUint32(h, crc32.ChecksumIEEE(h))
}

// start begins the records that follow commit id. It writes nothing: until the
// first record lands, the file still names the commit before and is ignored.
func (j *historyJournal) start(id uuid.UUID) {
	j.id, j.size, j.salt = id, 0, crc32.ChecksumIEEE(journalHead(id))
	if j.file == nil {
		return
	}
	if stat, err := j.file.Stat(); err == nil && stat.Size() > journalKeep {
		_ = j.file.Truncate(0)
	}
}

// append writes one record and syncs it. The caller adds the returned size to
// j.size once it has noted that the record is safe; until then, a retry writes
// over the same place.
func (j historyJournal) append(payload []byte) (int64, error) {
	var out []byte
	if j.size == 0 {
		out = journalHead(j.id)
	}
	out = binary.BigEndian.AppendUint32(out, uint32(len(payload)))
	out = binary.BigEndian.AppendUint32(out, crc32.Update(j.salt, crc32.IEEETable, payload))
	out = append(out, payload...)
	if _, err := j.file.WriteAt(out, j.size); err != nil {
		return 0, fmt.Errorf("write history journal: %w", err)
	}
	if err := syncData(j.file); err != nil {
		return 0, fmt.Errorf("sync history journal: %w", err)
	}
	return int64(len(out)), nil
}

// readJournal returns the commit that the journal follows, its records up to
// the first one that a power cut left unfinished, and where the next one goes.
func readJournal(path string) (id uuid.UUID, records [][]byte, size int64, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return uuid.Nil, nil, 0, nil
	}
	if err != nil {
		return uuid.Nil, nil, 0, fmt.Errorf("read history journal: %w", err)
	}
	if int64(len(data)) < journalHeader {
		return uuid.Nil, nil, 0, nil
	}
	copy(id[:], data[len(journalMagic):])
	if string(data[:journalHeader]) != string(journalHead(id)) {
		return uuid.Nil, nil, 0, nil
	}
	salt := crc32.ChecksumIEEE(data[:journalHeader])
	at := journalHeader
	for at+8 <= int64(len(data)) {
		n := int64(binary.BigEndian.Uint32(data[at:]))
		sum := binary.BigEndian.Uint32(data[at+4:])
		if n == 0 || at+8+n > int64(len(data)) || crc32.Update(salt, crc32.IEEETable, data[at+8:at+8+n]) != sum {
			break
		}
		records = append(records, data[at+8:at+8+n])
		at += 8 + n
	}
	return id, records, at, nil
}
