package storage

import (
	"context"
	"database/sql"
	"sync"
)

// DBTX is satisfied by both *sql.DB and *sql.Tx.
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
}

type txContextKey struct{}
type txCommitHooksKey struct{}

// TxCommitHooks collects side-effect callbacks (e.g. remote agent RPC pushes)
// that must execute strictly after the enclosing SQLite transaction commits.
type TxCommitHooks struct {
	mu    sync.Mutex
	hooks []func()
}

// NewTxCommitHooks constructs an empty post-commit hook collector.
func NewTxCommitHooks() *TxCommitHooks {
	return &TxCommitHooks{}
}

// Add registers a callback to invoke once the enclosing transaction commits.
func (h *TxCommitHooks) Add(fn func()) {
	if h == nil || fn == nil {
		return
	}
	h.mu.Lock()
	h.hooks = append(h.hooks, fn)
	h.mu.Unlock()
}

// Run drains and executes all registered post-commit hooks in registration order.
func (h *TxCommitHooks) Run() {
	if h == nil {
		return
	}
	h.mu.Lock()
	fns := h.hooks
	h.hooks = nil
	h.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// WithTx attaches an active *sql.Tx to ctx so downstream SQL stores share one atomic transaction.
func WithTx(ctx context.Context, tx *sql.Tx) context.Context {
	return context.WithValue(ctx, txContextKey{}, tx)
}

// TxFromContext returns the active *sql.Tx stored in ctx, or nil if none is active.
func TxFromContext(ctx context.Context) *sql.Tx {
	if ctx == nil {
		return nil
	}
	tx, _ := ctx.Value(txContextKey{}).(*sql.Tx)
	return tx
}

// WithTxCommitHooks attaches a post-commit hook collector to ctx.
func WithTxCommitHooks(ctx context.Context, hooks *TxCommitHooks) context.Context {
	return context.WithValue(ctx, txCommitHooksKey{}, hooks)
}

// TxCommitHooksFromContext returns the post-commit hook collector stored in ctx, or nil.
func TxCommitHooksFromContext(ctx context.Context) *TxCommitHooks {
	if ctx == nil {
		return nil
	}
	h, _ := ctx.Value(txCommitHooksKey{}).(*TxCommitHooks)
	return h
}

// OnTxCommit schedules fn to run strictly after the outer transaction commits.
// Returns false when no outer transaction hook collector is present in ctx,
// signaling callers to execute fn immediately.
func OnTxCommit(ctx context.Context, fn func()) bool {
	if h := TxCommitHooksFromContext(ctx); h != nil {
		h.Add(fn)
		return true
	}
	return false
}

// WithoutTx clears any ambient transaction and post-commit hook collector from ctx
// so post-commit hooks can safely open fresh DB transactions.
func WithoutTx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	ctx = context.WithValue(ctx, txContextKey{}, (*sql.Tx)(nil))
	ctx = context.WithValue(ctx, txCommitHooksKey{}, (*TxCommitHooks)(nil))
	return ctx
}

// DBTXFromContext returns the ambient *sql.Tx when present in ctx, otherwise fallback.
func DBTXFromContext(ctx context.Context, fallback *sql.DB) DBTX {
	if tx := TxFromContext(ctx); tx != nil {
		return tx
	}
	return fallback
}
