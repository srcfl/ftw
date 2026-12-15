// Package parquet is a compile-only stand-in for the parts of
// github.com/parquet-go/parquet-go that internal/state calls (see go.mod).
// Every entry point fails, so no caller can mistake it for a real reader.
package parquet

import (
	"errors"
	"io"
)

// ErrUnsupported is what every operation returns.
var ErrUnsupported = errors.New("parquet: not available in this build (wasm)")

// File mirrors parquet.File.
type File struct{}

// NumRows mirrors (*parquet.File).NumRows.
func (*File) NumRows() int64 { return 0 }

// OpenFile always fails in this build.
func OpenFile(io.ReaderAt, int64, ...any) (*File, error) { return nil, ErrUnsupported }

// Row mirrors parquet.Row.
type Row []any

// Reader mirrors parquet.Reader.
type Reader struct{}

// NewReader mirrors parquet.NewReader.
func NewReader(any, ...any) *Reader { return &Reader{} }

func (*Reader) ReadRows([]Row) (int, error) { return 0, ErrUnsupported }
func (*Reader) Close() error                { return nil }

// GenericReader mirrors parquet.GenericReader.
type GenericReader[T any] struct{}

// NewGenericReader mirrors parquet.NewGenericReader.
func NewGenericReader[T any](any, ...any) *GenericReader[T] { return &GenericReader[T]{} }

func (*GenericReader[T]) Read([]T) (int, error) { return 0, ErrUnsupported }
func (*GenericReader[T]) Close() error          { return nil }
