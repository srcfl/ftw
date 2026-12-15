// Package sqlite is a compile-only stand-in for modernc.org/sqlite in the
// Homey wasm build (see go.mod). It registers no database/sql driver, so
// sql.Open("sqlite", …) fails with "unknown driver" and nothing can believe
// it has stored anything. It keeps the types internal/state names.
package sqlite

import (
	"database/sql/driver"
	"errors"
)

// Error mirrors modernc.org/sqlite.Error.
type Error struct {
	msg  string
	code int
}

func (e *Error) Error() string { return e.msg }

// Code returns the SQLite result code.
func (e *Error) Code() int { return e.code }

// ErrUnsupported is returned by every stand-in operation.
var ErrUnsupported = errors.New("sqlite: not available in this build (wasm)")

// Backup mirrors modernc.org/sqlite.Backup.
type Backup struct{}

func (b *Backup) Step(n int32) (bool, error)   { return false, ErrUnsupported }
func (b *Backup) Finish() error                { return ErrUnsupported }
func (b *Backup) Remaining() int               { return 0 }
func (b *Backup) PageCount() int               { return 0 }
func (b *Backup) Commit() (driver.Conn, error) { return nil, ErrUnsupported }
