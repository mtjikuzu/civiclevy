package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type commandKey struct{ store *Store }

type command struct {
	tx    pgx.Tx
	guard func(context.Context, pgx.Tx) error
	after []func(context.Context)
}

// WithCommand binds a synchronous command and its receipt to one commit.
// The first database call acquires the connection and checks ownership.
// Service WithTx calls use savepoints, retaining their rollback boundaries.
// Only this store participates. Other modules keep their own transactions.
func (s *Store) WithCommand(ctx context.Context, guard func(context.Context, pgx.Tx) error, run func(context.Context) error) error {
	c := &command{guard: guard}
	defer func() {
		if c.tx != nil {
			_ = c.tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	if err := run(context.WithValue(ctx, commandKey{s}, c)); err != nil {
		return err
	}
	if c.tx != nil {
		if err := c.tx.Commit(ctx); err != nil {
			return err
		}
	}
	for _, fn := range c.after {
		fn(ctx)
	}
	return nil
}

// AfterCommit runs follow-up work immediately unless the service transaction
// is part of a larger command. In that case wait for the enclosing commit.
func (s *Store) AfterCommit(ctx context.Context, fn func(context.Context)) {
	if c, ok := ctx.Value(commandKey{s}).(*command); ok {
		c.after = append(c.after, fn)
		return
	}
	fn(ctx)
}

type database interface {
	DBTX
	Begin(context.Context) (pgx.Tx, error)
}

func (s *Store) database(ctx context.Context) (database, error) {
	c, ok := ctx.Value(commandKey{s}).(*command)
	if !ok {
		return s.pool, nil
	}
	if c.tx == nil {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return nil, err
		}
		if err := c.guard(ctx, tx); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return nil, err
		}
		c.tx = tx
	}
	return c.tx, nil
}

type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }
