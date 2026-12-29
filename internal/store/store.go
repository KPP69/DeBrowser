// Package store is DeBrowser's repository layer: it owns all SQL for
// the core models and isolates it from the business logic above.
// Repositories never import each other; cross-model atomic work goes
// through Store.WithTx, which runs several repository calls inside
// one database transaction.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	"github.com/KPP69/DeBrowser/internal/database"
)

// querier is the subset of *sql.DB and *sql.Tx the repositories use,
// so the same code runs inside and outside transactions.
type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

type txQuerier struct{ *sql.Tx }

func (t txQuerier) QueryRowContext(ctx context.Context, query string, args ...any) rowScanner {
	return t.Tx.QueryRowContext(ctx, query, args...)
}

type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) rowScanner
}

// Store groups the repositories over one database handle (or one
// transaction, inside WithTx).
type cachedQuerier struct {
	db     *sql.DB
	mu     sync.RWMutex
	closed bool
	stmts  map[string]*sql.Stmt
}

func newCachedQuerier(db *sql.DB) *cachedQuerier {
	return &cachedQuerier{db: db, stmts: make(map[string]*sql.Stmt, 32)}
}

func (c *cachedQuerier) stmt(ctx context.Context, query string) (*sql.Stmt, error) {
	c.mu.RLock()
	if c.closed {
		c.mu.RUnlock()
		return nil, sql.ErrConnDone
	}
	st := c.stmts[query]
	c.mu.RUnlock()
	if st != nil {
		return st, nil
	}
	prepared, err := c.db.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = prepared.Close()
		return nil, sql.ErrConnDone
	}
	if existing := c.stmts[query]; existing != nil {
		c.mu.Unlock()
		_ = prepared.Close()
		return existing, nil
	}
	c.stmts[query] = prepared
	c.mu.Unlock()
	return prepared, nil
}

func (c *cachedQuerier) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	st, err := c.stmt(ctx, query)
	if err != nil {
		if errors.Is(err, sql.ErrConnDone) {
			return nil, err
		}
		return c.db.ExecContext(ctx, query, args...)
	}
	return st.ExecContext(ctx, args...)
}

func (c *cachedQuerier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	st, err := c.stmt(ctx, query)
	if err != nil {
		if errors.Is(err, sql.ErrConnDone) {
			return nil, err
		}
		return c.db.QueryContext(ctx, query, args...)
	}
	return st.QueryContext(ctx, args...)
}

func (c *cachedQuerier) QueryRowContext(ctx context.Context, query string, args ...any) rowScanner {
	st, err := c.stmt(ctx, query)
	if err != nil {
		if errors.Is(err, sql.ErrConnDone) {
			return errRow{err: sql.ErrConnDone}
		}
		return c.db.QueryRowContext(ctx, query, args...)
	}
	return st.QueryRowContext(ctx, args...)
}

func (c *cachedQuerier) isClosed() bool {
	c.mu.RLock()
	closed := c.closed
	c.mu.RUnlock()
	return closed
}

func (c *cachedQuerier) Close() error {
	c.mu.Lock()
	c.closed = true
	stmts := c.stmts
	c.stmts = nil
	c.mu.Unlock()
	var firstErr error
	for _, st := range stmts {
		if err := st.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

type Store struct {
	db *database.DB // nil when bound to a transaction
	q  querier
	tx bool
}

// New returns a Store over db.
func New(db *database.DB) *Store {
	return &Store{db: db, q: newCachedQuerier(db.SQL())}
}

// Close releases any cached prepared statements held by this Store.
func (s *Store) Close() error {
	if cq, ok := s.q.(*cachedQuerier); ok {
		return cq.Close()
	}
	return nil
}

// WithTx runs fn with a transaction-bound Store: every repository call
// made through the Store passed to fn participates in the same
// transaction, which commits when fn returns nil and rolls back
// otherwise. Nested WithTx calls are rejected.
func (s *Store) WithTx(ctx context.Context, fn func(tx *Store) error) error {
	if s.tx {
		return fmt.Errorf("store: nested transactions are not supported")
	}
	if cq, ok := s.q.(*cachedQuerier); ok && cq.isClosed() {
		return fmt.Errorf("store: begin transaction: %w", sql.ErrConnDone)
	}
	return s.db.WithTx(ctx, func(sqlTx *sql.Tx) error {
		return fn(&Store{q: txQuerier{sqlTx}, tx: true})
	})
}

// NewID returns a random RFC 4122 version 4 UUID. It is exported so
// the service layer can pre-generate an instance ID when derived data
// (such as the default profile directory profiles/<id>) must be known
// before the row is inserted.
func NewID() (string, error) {
	return newID()
}

// newID returns a random RFC 4122 version 4 UUID. IDs are generated in
// the application so rows can be referenced before they are inserted.
func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("store: generate id: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// ErrNotFound is returned by single-row lookups that match nothing.
var ErrNotFound = fmt.Errorf("store: not found")

func nullStr(p *string) sql.NullString {
	if p == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *p, Valid: true}
}

func nullEmptyStr(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

type rowScanner interface{ Scan(dest ...any) error }

func ensureID(id string) (string, error) {
	if id != "" {
		return id, nil
	}
	return newID()
}

func queryOne[T any](ctx context.Context, q querier, op string, scan func(rowScanner) (T, error), query string, args ...any) (T, error) {
	v, err := scan(q.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		var zero T
		return zero, ErrNotFound
	}
	if err != nil {
		var zero T
		return zero, fmt.Errorf("store: %s: %w", op, err)
	}
	return v, nil
}

func queryList[T any](ctx context.Context, q querier, op string, scan func(rowScanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", op, err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]T, 0, 64)
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("store: %s: %w", op, err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: %s: %w", op, err)
	}
	return out, nil
}

func execWrap(ctx context.Context, q querier, op, query string, args ...any) error {
	if _, err := q.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("store: %s: %w", op, err)
	}
	return nil
}

func execAffected(ctx context.Context, q querier, op, query string, args ...any) error {
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("store: %s: %w", op, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: %s: %w", op, err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
