package state

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
)

type slowHistoryRollbackDriver struct {
	queryNeedle string
	execNeedle  string
	blocked     chan struct{}
	base        sqlite.Driver
	armed       atomic.Bool
	started     chan struct{}
	release     chan struct{}
}

func (d *slowHistoryRollbackDriver) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &slowHistoryRollbackConn{Conn: c, d: d}, nil
}

type slowHistoryRollbackConn struct {
	driver.Conn
	d *slowHistoryRollbackDriver
}

func (c *slowHistoryRollbackConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &slowHistoryRollbackTx{Tx: tx, d: c.d}, nil
}

func (c *slowHistoryRollbackConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	r, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	target := c.d.queryNeedle == "" && isHistoryTestWrite(query)
	if c.d.execNeedle != "" {
		target = strings.Contains(query, c.d.execNeedle)
	}
	if err == nil && ctx.Done() != nil && target && c.d.armed.CompareAndSwap(true, false) {
		if c.d.blocked != nil {
			close(c.d.blocked)
		}
		<-ctx.Done()
		// Let database/sql's cancellation goroutine claim the Tx before the
		// driver returns, while this operation still owns the connection lock.
		time.Sleep(20 * time.Millisecond)
		return r, ctx.Err()
	}
	return r, err
}

func (c *slowHistoryRollbackConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.d.queryNeedle != "" && strings.Contains(query, c.d.queryNeedle) && c.d.armed.CompareAndSwap(true, false) {
		close(c.d.blocked)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *slowHistoryRollbackConn) ResetSession(ctx context.Context) error {
	return c.Conn.(driver.SessionResetter).ResetSession(ctx)
}

func (c *slowHistoryRollbackConn) IsValid() bool { return c.Conn.(driver.Validator).IsValid() }

type slowHistoryRollbackTx struct {
	driver.Tx
	d *slowHistoryRollbackDriver
}

func (tx *slowHistoryRollbackTx) Rollback() error {
	if tx.d.release != nil {
		select {
		case <-tx.d.started:
		default:
			close(tx.d.started)
			<-tx.d.release
		}
	}
	return tx.Tx.Rollback()
}

func isHistoryTestWrite(query string) bool {
	q := strings.ToUpper(strings.TrimSpace(query))
	return strings.HasPrefix(q, "INSERT ") || strings.HasPrefix(q, "UPDATE ") || strings.HasPrefix(q, "DELETE ")
}

// A writer outside collection holds historyWriteMu until SQLite has rolled a
// cancelled transaction back.
func TestHistoryWriterWaitsForCancelledRollback(t *testing.T) {
	s := freshStore(t)
	if err := s.history.Close(); err != nil {
		t.Fatal(err)
	}
	d := &slowHistoryRollbackDriver{blocked: make(chan struct{}), started: make(chan struct{}), release: make(chan struct{})}
	name := fmt.Sprintf("maintenance-rollback-%d", time.Now().UnixNano())
	sql.Register(name, d)
	var err error
	s.history, err = sql.Open(name, s.historyPath+strings.Replace(sqlitePragmas, "synchronous(NORMAL)", "synchronous(FULL)", 1))
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	defer release.Do(func() { close(d.release) })
	run := func(ctx context.Context) error {
		return s.writeArchiveBatch(ctx, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO history_site_cursor(key,value) VALUES ('rollback-test',1)`)
			return err
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	// Cancel once the write is under way, so the rollback held below
	// is that write's. A deadline could land earlier, in a
	// read that holds no writer mutex yet.
	select {
	case <-d.blocked:
	case err := <-done:
		t.Fatalf("the write ended before it wrote: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the write did not start")
	}
	cancel()
	select {
	case <-d.started:
	case err := <-done:
		t.Fatalf("the write ended before rollback: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the write did not start rollback")
	}
	waitCtx, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	lockErr := lockContext(waitCtx, s.historyWriteMu.TryLock)
	stop()
	if lockErr == nil {
		s.historyWriteMu.Unlock()
	}
	release.Do(func() { close(d.release) })
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the write did not finish after rollback")
	}
	if lockErr == nil {
		t.Fatal("the write released the writer mutex before SQLite rollback finished")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled write: %v", err)
	}
	if err := run(context.Background()); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
}
