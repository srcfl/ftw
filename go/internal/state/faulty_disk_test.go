package state

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
)

// faultyDisk stands in for a card under history.db that is slow, refuses
// writes, or loses the answer to a commit that did land.
type faultyDisk struct {
	base    sqlite.Driver
	refuse  atomic.Bool
	lie     atomic.Bool // the next commit lands and reports an error
	slow    atomic.Int64
	commits atomic.Int64
}

var errFaultyDisk = errors.New("the test's disk refuses")

// faultyHistory puts the faults under a store that does not collect yet.
func faultyHistory(t testing.TB, s *Store) *faultyDisk {
	t.Helper()
	if s.live.Load() != nil {
		t.Fatal("the store collects already")
	}
	if err := s.history.Close(); err != nil {
		t.Fatal(err)
	}
	d := &faultyDisk{}
	name := fmt.Sprintf("faulty-history-%d", time.Now().UnixNano())
	sql.Register(name, d)
	var err error
	if s.history, err = sql.Open(name, s.historyPath+strings.Replace(sqlitePragmas, "synchronous(NORMAL)", "synchronous(FULL)", 1)); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *faultyDisk) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &faultyConn{c.(sqliteConn), d}, nil
}

type sqliteConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.SessionResetter
	driver.Validator
}

type faultyConn struct {
	sqliteConn
	d *faultyDisk
}

func (c *faultyConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if c.d.refuse.Load() {
		return nil, errFaultyDisk
	}
	tx, err := c.sqliteConn.BeginTx(ctx, opts)
	return &faultyTx{tx, c.d}, err
}

type faultyTx struct {
	driver.Tx
	d *faultyDisk
}

func (tx *faultyTx) Commit() error {
	time.Sleep(time.Duration(tx.d.slow.Load()))
	if tx.d.refuse.Load() {
		return errors.Join(errFaultyDisk, tx.Tx.Rollback())
	}
	tx.d.commits.Add(1)
	err := tx.Tx.Commit()
	if tx.d.lie.CompareAndSwap(true, false) {
		return errFaultyDisk
	}
	return err
}

// flushSoon flushes once the store is ready to try history.db again.
func flushSoon(t testing.TB, s *Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for {
		err := s.FlushHistory(ctx)
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
