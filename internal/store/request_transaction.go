package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// requestPool preserves existing store transaction boundaries as savepoints
// inside an API Key mutation. Authorization is rechecked before the outer
// commit, so rejected or concurrently revoked writes cannot partially persist.
type requestTransactionKey struct{}
type sessionConnectionKey struct{}
type requestPool struct{ *pgxpool.Pool }
type storePool interface {
	Begin(context.Context) (pgx.Tx, error)
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
	Acquire(context.Context) (*pgxpool.Conn, error)
	Close()
	Ping(context.Context) error
	Config() *pgxpool.Config
	Stat() *pgxpool.Stat
}

// A session advisory lock and the operations it protects share one connection.
// API-key transactions take precedence and continue to nest via savepoints.
type requestExecutor interface {
	storeExecutor
	Begin(context.Context) (pgx.Tx, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}

func (p *requestPool) executor(ctx context.Context) requestExecutor {
	if tx, ok := ctx.Value(requestTransactionKey{}).(pgx.Tx); ok {
		return tx
	}
	if conn, ok := ctx.Value(sessionConnectionKey{}).(*pgxpool.Conn); ok {
		return conn
	}
	return p.Pool
}
func (p *requestPool) Begin(ctx context.Context) (pgx.Tx, error) {
	return p.executor(ctx).Begin(ctx)
}
func (p *requestPool) BeginTx(ctx context.Context, o pgx.TxOptions) (pgx.Tx, error) {
	if tx, ok := ctx.Value(requestTransactionKey{}).(pgx.Tx); ok {
		return tx.Begin(ctx)
	}
	if conn, ok := ctx.Value(sessionConnectionKey{}).(*pgxpool.Conn); ok {
		return conn.BeginTx(ctx, o)
	}
	return p.Pool.BeginTx(ctx, o)
}
func (s *Store) withReadOnlyNoJIT(ctx context.Context, isolation pgx.TxIsoLevel, read func(requestExecutor) error) error {
	// Compiling the access predicates can cost more than reading a whole page.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: isolation, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	return readAndRollbackNoJIT(ctx, tx, read)
}

// readAndRollbackNoJIT takes ownership of a fresh transaction or savepoint.
func readAndRollbackNoJIT(ctx context.Context, tx pgx.Tx, read func(requestExecutor) error) (err error) {
	defer func() {
		// Roll back even on success: releasing a nested savepoint would carry
		// SET LOCAL into the rest of the caller's request transaction.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if rollbackErr := tx.Rollback(cleanup); err == nil {
			err = rollbackErr
		}
	}()
	if _, err := tx.Exec(ctx, "SET LOCAL jit = off"); err != nil {
		return err
	}
	return read(tx)
}

func (p *requestPool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return p.executor(ctx).Exec(ctx, sql, args...)
}
func (p *requestPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return p.executor(ctx).Query(ctx, sql, args...)
}
func (p *requestPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return p.executor(ctx).QueryRow(ctx, sql, args...)
}
func (p *requestPool) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	return p.executor(ctx).SendBatch(ctx, b)
}

// WithoutRequestTransaction is used for post-commit audit and last-use writes.
func WithoutRequestTransaction(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestTransactionKey{}, nil)
}

func HasRequestTransaction(ctx context.Context) bool {
	_, ok := ctx.Value(requestTransactionKey{}).(pgx.Tx)
	return ok
}

// UsesSingleConnection reports whether sibling DB operations must run sequentially.
func UsesSingleConnection(ctx context.Context) bool {
	_, pinned := ctx.Value(sessionConnectionKey{}).(*pgxpool.Conn)
	return pinned || HasRequestTransaction(ctx)
}

type requestCommitCallbacksKey struct{}

// AfterRequestCommit queues notifications that must observe committed state.
// It returns false for ordinary requests, which keep their existing behavior.
func AfterRequestCommit(ctx context.Context, callback func()) bool {
	if !HasRequestTransaction(ctx) {
		return false
	}
	if callbacks, ok := ctx.Value(requestCommitCallbacksKey{}).(*[]func()); ok {
		*callbacks = append(*callbacks, callback)
		return true
	}
	return false
}
func runAfterCommit(ctx context.Context, callback func()) {
	if AfterRequestCommit(ctx, callback) {
		return
	}
	callback()
}
