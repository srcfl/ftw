package state

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const configurationKey = "settings/config_v1"

var ErrConfigurationConflict = errors.New("settings changed; reload them before saving")

type Configuration struct {
	Version  int             `json:"version"`
	Revision int64           `json:"revision"`
	Document json.RawMessage `json:"document"`
}

func decodeConfiguration(raw string) (Configuration, error) {
	var c Configuration
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return c, fmt.Errorf("read settings: %w", err)
	}
	if c.Version != 1 || c.Revision < 1 || !json.Valid(c.Document) {
		return c, errors.New("unsupported or invalid settings document")
	}
	return c, nil
}

// ReadConfiguration opens the existing database without creating, migrating or
// healing it. A missing or unreadable authority must never fall back to YAML.
func ReadConfiguration(path string) (Configuration, error) {
	db, err := sql.Open("sqlite", ReadOnlyDatabaseURI(path))
	if err != nil {
		return Configuration{}, err
	}
	defer db.Close()
	var raw string
	if err := db.QueryRow(`SELECT value FROM config WHERE key = ?`, configurationKey).Scan(&raw); err != nil {
		return Configuration{}, fmt.Errorf("read stored settings: %w", err)
	}
	return decodeConfiguration(raw)
}

// ReadOnlyDatabaseURI encodes a local SQLite path, including Windows drives.
func ReadOnlyDatabaseURI(path string) string {
	path = filepath.ToSlash(path)
	if strings.HasPrefix(path, "//?/UNC/") {
		path = "//" + strings.TrimPrefix(path, "//?/UNC/")
	} else {
		path = strings.TrimPrefix(path, "//?/")
	}
	// A Windows drive is part of the URI path, never its authority.
	if len(path) > 1 && path[1] == ':' {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
	return u.String()
}

func (s *Store) Configuration() (Configuration, bool, error) {
	raw, found, err := s.ConfigValue(configurationKey)
	if err != nil || !found {
		return Configuration{}, found, err
	}
	c, err := decodeConfiguration(raw)
	return c, true, err
}

func escapeConfigPrefix(prefix string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(prefix)
}

// LoadConfigByPrefix returns unwatched config rows whose keys start with prefix.
func (s *Store) LoadConfigByPrefix(prefix string) (map[string]string, error) {
	if s == nil || s.db == nil || prefix == "" {
		return map[string]string{}, nil
	}
	rows, err := s.db.Query(`SELECT key, value FROM config WHERE key LIKE ? ESCAPE '\'`, escapeConfigPrefix(prefix)+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key] = value
	}
	return out, rows.Err()
}

// ConfigValue distinguishes a missing legacy key from a failed read.
func (s *Store) ConfigValue(key string) (string, bool, error) {
	var raw string
	err := s.db.QueryRow(`SELECT value FROM config WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return raw, err == nil, err
}

// DurableWriteTimeout bounds one durable settings write: the wait for a
// connection, the write lock and the synced commit. A caller that confirms a
// save to the owner waits at least this long, or it reports a failure while
// the write is still on its way to the SD card.
const DurableWriteTimeout = 5 * time.Second

// durableConfigWrite gives only this writer a FULL synchronous connection.
// History keeps its existing policy. FULL syncs the WAL before acknowledging
// settings, rather than waiting for a later checkpoint.
func (s *Store) durableConfigWrite(write func(*sql.Tx) error) error {
	return s.durableConfigWriteContext(context.Background(), write)
}

func (s *Store) durableConfigWriteContext(parent context.Context, write func(*sql.Tx) error) error {
	ctx, cancel := context.WithTimeout(parent, DurableWriteTimeout)
	defer cancel()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var synchronous int
	if err := conn.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&synchronous); err != nil {
		return err
	}
	defer func() {
		restore, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		if _, err := conn.ExecContext(restore, fmt.Sprintf(`PRAGMA synchronous=%d`, synchronous)); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	if _, err := conn.ExecContext(ctx, `PRAGMA synchronous=FULL`); err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Take the write lock before write reads anything. SQLite does not wait
	// out busy_timeout for a transaction that read first and then writes: it
	// returns SQLITE_BUSY at once while another connection is writing, since
	// waiting there could deadlock. SaveDriverSecret and SaveConfiguration
	// both read first, so a rotated OAuth token was refused by any
	// concurrent write. The statement changes no row.
	if _, err := tx.ExecContext(ctx, `UPDATE config SET value = value WHERE 0`); err != nil {
		return err
	}
	err = write(tx)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil && ctx.Err() != nil {
		return errors.Join(err, ctx.Err())
	}
	return err
}

// SaveConfigContext preserves the durable config contract while allowing a
// background model update to cancel without spending another full five seconds.
func (s *Store) SaveConfigContext(ctx context.Context, key, value string) error {
	return s.durableConfigWriteContext(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO config (key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
		return err
	})
}

func saveConfigValues(tx *sql.Tx, values map[string]string) error {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, err := tx.Exec(`INSERT INTO config (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, values[key]); err != nil {
			return err
		}
	}
	return nil
}

// SaveConfigValues commits related settings together before callers publish
// them to the running system. It leaves runtime/model keys alone.
func (s *Store) SaveConfigValues(values map[string]string) error {
	return s.durableConfigWrite(func(tx *sql.Tx) error { return saveConfigValues(tx, values) })
}

// SaveConfiguration compares the revision and commits the complete document
// with its legacy credential rows. Revision zero means first import only.
func (s *Store) SaveConfiguration(document []byte, expected int64, credentials map[string]string) (int64, error) {
	if !json.Valid(document) {
		return 0, errors.New("invalid settings JSON")
	}
	next := expected + 1
	err := s.durableConfigWrite(func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRow(`SELECT value FROM config WHERE key = ?`, configurationKey).Scan(&raw)
		var actual int64
		if err == nil {
			current, err := decodeConfiguration(raw)
			if err != nil {
				return err
			}
			actual = current.Revision
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if actual != expected {
			return ErrConfigurationConflict
		}
		encoded, err := json.Marshal(Configuration{Version: 1, Revision: next, Document: document})
		if err != nil {
			return err
		}
		values := make(map[string]string, len(credentials)+1)
		for k, v := range credentials {
			values[k] = v
		}
		values[configurationKey] = string(encoded)
		if err := saveConfigValues(tx, values); err != nil {
			return err
		}
		return mirrorDriverSecrets(tx, document)
	})
	if err != nil {
		return 0, err
	}
	return next, nil
}

// RestoreConfiguration puts back a settings document read earlier, as the
// next revision, and mirrors its driver secrets as SaveConfiguration does.
// It changes nothing when the stored document is the same, and leaves every
// other config row alone. It opens the database at path without migrating
// it; call it before Core opens its store.
func RestoreConfiguration(path string, saved Configuration) (bool, error) {
	if saved.Version != 1 || !json.Valid(saved.Document) {
		return false, errors.New("invalid saved settings")
	}
	db, err := sql.Open("sqlite", strings.Replace(ReadOnlyDatabaseURI(path), "mode=ro", "mode=rw", 1))
	if err != nil {
		return false, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA synchronous=FULL`); err != nil {
		return false, err
	}
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE config SET value = value WHERE 0`); err != nil {
		return false, err
	}
	var raw string
	var revision int64
	switch err := tx.QueryRow(`SELECT value FROM config WHERE key = ?`, configurationKey).Scan(&raw); {
	case err == nil:
		current, err := decodeConfiguration(raw)
		if err != nil {
			return false, err
		}
		if bytes.Equal(current.Document, saved.Document) {
			return false, nil
		}
		revision = current.Revision
	case !errors.Is(err, sql.ErrNoRows):
		return false, err
	}
	encoded, err := json.Marshal(Configuration{Version: 1, Revision: revision + 1, Document: saved.Document})
	if err != nil {
		return false, err
	}
	if err := saveConfigValues(tx, map[string]string{configurationKey: string(encoded)}); err != nil {
		return false, err
	}
	if err := mirrorDriverSecrets(tx, saved.Document); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// SavePlannerPreferences changes an existing planner mode in the same
// transaction. A concurrently saved manual mode keeps its place.
func (s *Store) SavePlannerPreferences(values map[string]string, plannerModes []string, mapped string) error {
	return s.durableConfigWrite(func(tx *sql.Tx) error {
		if err := saveConfigValues(tx, values); err != nil {
			return err
		}
		if len(plannerModes) == 0 {
			return nil
		}
		args := []any{mapped}
		for _, mode := range plannerModes {
			args = append(args, mode)
		}
		_, err := tx.Exec(`UPDATE config SET value = ? WHERE key = 'mode' AND value IN (`+strings.TrimSuffix(strings.Repeat("?,", len(plannerModes)), ",")+`)`, args...)
		return err
	})
}
