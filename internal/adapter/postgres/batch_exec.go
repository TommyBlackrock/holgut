package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/TommyBlackrock/holgut/internal/audit"
	"github.com/TommyBlackrock/holgut/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *txStore) setBatchTimeouts(ctx context.Context, o domain.BatchOptions) error {
	const timeouts = `SELECT pg_catalog.set_config('statement_timeout',$1,true),pg_catalog.set_config('lock_timeout',$2,true)`
	if _, err := s.tx.ExecContext(ctx, timeouts, fmt.Sprintf("%dms", o.StatementTimeout.Milliseconds()), fmt.Sprintf("%dms", o.LockTimeout.Milliseconds())); err != nil {
		return fmt.Errorf("set local batch timeouts: %w", err)
	}
	return nil
}

func (s *txStore) batchTarget(ctx context.Context, b *domain.Batch, p *domain.Checkpoint, o domain.BatchOptions) (string, string, error) {
	if err := s.setBatchTimeouts(ctx, o); err != nil {
		return "", "", err
	}
	table := pgx.Identifier{s.target.Schema, b.Table}.Sanitize()
	key := pgx.Identifier{b.Key}.Sanitize()
	if _, err := s.tx.ExecContext(ctx, "LOCK TABLE ONLY "+table+" IN ROW EXCLUSIVE MODE"); err != nil {
		return "", "", fmt.Errorf("lock batch table: %w", err)
	}
	const query = `SELECT c.oid,c.reltuples::bigint FROM pg_catalog.pg_class c
	JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
	JOIN pg_catalog.pg_index i ON i.indrelid=c.oid AND i.indisprimary AND i.indisvalid AND i.indnkeyatts=1
	JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attnum=i.indkey[0]
	WHERE n.nspname=$1 AND c.relname=$2 AND a.attname=$3 AND a.atttypid IN (20,21,23)
	AND c.relkind='r' AND c.relpersistence='p' AND NOT c.relhassubclass
	AND pg_catalog.pg_table_is_visible(c.oid) AND NOT pg_catalog.row_security_active(c.oid)`
	var oid int64
	err := s.tx.QueryRowContext(ctx, query, s.target.Schema, b.Table, b.Key).Scan(&oid, &p.EstimatedRows)
	if errors.Is(err, sql.ErrNoRows) || err == nil && p.TableOID != 0 && p.TableOID != oid {
		return "", "", audit.ErrBatchTarget
	}
	if err != nil {
		return "", "", fmt.Errorf("verify batch key: %w", err)
	}
	p.TableOID = oid
	return table, key, nil
}

func (s *txStore) StartBatch(ctx context.Context, m domain.Migration, p *domain.Checkpoint, o domain.BatchOptions) error {
	table, key, err := s.batchTarget(ctx, m.Batch, p, o)
	if err != nil {
		return err
	}
	// Down keeps the original Up high-water mark.
	if p.Direction == domain.DirectionDown {
		return nil
	}
	if err := s.tx.QueryRowContext(ctx, "SELECT max("+key+") FROM "+table).Scan(&p.HighWater); err != nil {
		return fmt.Errorf("capture batch upper bound: %w", err)
	}
	return nil
}

func (s *txStore) ExecBatch(ctx context.Context, m domain.Migration, p *domain.Checkpoint, o domain.BatchOptions) error {
	table, key, err := s.batchTarget(ctx, m.Batch, p, o)
	if err != nil {
		return err
	}
	if p.HighWater == nil {
		p.State = domain.BatchCompleted
		return nil
	}
	order, compare := "ASC", ">"
	if p.Direction == domain.DirectionDown {
		order, compare = "DESC", "<"
	}
	query := "SELECT " + key + " FROM " + table + " WHERE " + key + " <= $1"
	args := []any{*p.HighWater, o.Size}
	if p.Cursor != nil {
		query += " AND " + key + " " + compare + " $3"
		args = append(args, *p.Cursor)
	}
	query += " ORDER BY " + key + " " + order + " LIMIT $2 FOR UPDATE"
	keys, err := batchKeys(ctx, s.tx, query, args)
	if err != nil {
		return fmt.Errorf("select batch keys: %w", err)
	}
	if len(keys) > 0 {
		body, err := migrationSQL(m, p.Direction)
		if err != nil {
			return err
		}
		res, err := s.tx.ExecContext(ctx, body, keys)
		if err != nil {
			return fmt.Errorf("execute batch: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("count batch updates: %w", err)
		}
		if n != int64(len(keys)) {
			return audit.ErrBatchTarget
		}
		last := keys[len(keys)-1]
		p.Cursor = &last
		p.Processed += n
		p.Batches++
	}
	if len(keys) < o.Size || p.Direction == domain.DirectionUp && *p.Cursor == *p.HighWater {
		p.State = domain.BatchCompleted
	} else if p.Direction == domain.DirectionDown {
		// Do not pause on an exact multiple when there are no lower keys left.
		var more bool
		if err := s.tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM "+table+" WHERE "+key+" < $1)", *p.Cursor).Scan(&more); err != nil {
			return fmt.Errorf("check lower bound: %w", err)
		}
		if !more {
			p.State = domain.BatchCompleted
		}
	}
	return nil
}

func batchKeys(ctx context.Context, tx *sql.Tx, query string, args []any) (keys []int64, err error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		keys = append(keys, id)
	}
	return keys, rows.Err()
}
