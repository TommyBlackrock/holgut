package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

// Use planner estimates only. Size functions opening the target relation
// can wait behind DDL, and a partition parent's own pages exclude its leaves.
const tableStatsSQL = `
SELECT requested."schema", requested."table", n.nspname,
       CASE WHEN c.relkind='p' OR c.relhassubclass THEN 'partitioned_or_inherited'
            WHEN c.relkind<>'r' THEN 'unsupported'
            WHEN c.reltuples<0 THEN 'unknown'
            ELSE 'estimated' END,
       CASE WHEN c.relkind='r' AND NOT c.relhassubclass AND c.reltuples>=0
            THEN c.relpages::bigint * pg_catalog.current_setting('block_size')::bigint END,
       CASE WHEN c.relkind='r' AND NOT c.relhassubclass AND c.reltuples>=0
            THEN c.reltuples::bigint END
FROM pg_catalog.jsonb_to_recordset($1::jsonb) AS requested("schema" text, "table" text)
JOIN pg_catalog.pg_class c ON c.relname=requested."table"::name
JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
WHERE (requested."schema"='' AND pg_catalog.pg_table_is_visible(c.oid)
       OR requested."schema"<>'' AND n.nspname=requested."schema"::name)
  AND pg_catalog.has_schema_privilege(n.oid,'USAGE')`

func readTableStats(ctx context.Context, tx *sql.Tx, refs []domain.TableRef) (stats map[domain.TableRef]domain.TableStats, err error) {
	data, err := json.Marshal(refs)
	if err != nil {
		return nil, fmt.Errorf("encode table references: %w", err)
	}
	rows, err := tx.QueryContext(ctx, tableStatsSQL, string(data))
	if err != nil {
		return nil, fmt.Errorf("query table statistics: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close table statistics: %w", closeErr))
		}
	}()
	stats = make(map[domain.TableRef]domain.TableStats, len(refs))
	for rows.Next() {
		var ref domain.TableRef
		var s domain.TableStats
		if err := rows.Scan(&ref.Schema, &ref.Table, &s.Schema, &s.State, &s.Bytes, &s.Rows); err != nil {
			return nil, fmt.Errorf("scan table statistics: %w", err)
		}
		stats[ref] = s
	}
	return stats, rows.Err()
}
