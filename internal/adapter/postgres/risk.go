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
WITH targets AS (
    SELECT requested."schema", requested."table", n.nspname, c.oid,
           c.relkind, c.relhassubclass, c.reltuples, c.relpages
    FROM pg_catalog.jsonb_to_recordset($1::jsonb) AS requested("schema" text, "table" text)
    JOIN pg_catalog.pg_class c ON c.relname=requested."table"::name
    JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
    WHERE (requested."schema"='' AND pg_catalog.pg_table_is_visible(c.oid)
           OR requested."schema"<>'' AND n.nspname=requested."schema"::name)
      AND pg_catalog.has_schema_privilege(n.oid,'USAGE')
), tables AS (
    SELECT DISTINCT oid FROM targets WHERE relkind IN ('r', 'p')
), edges AS (
    SELECT t.oid AS target, fk.conrelid AS dependent, fk.conname AS constraint_name
    FROM tables t
    JOIN pg_catalog.pg_constraint fk ON fk.confrelid=t.oid AND fk.contype='f'
    -- Ignore inherited copies on referencing partitions, but keep a direct
    -- reference to a leaf if the parent constraint targets a different OID.
    WHERE NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_constraint parent
        WHERE parent.oid=fk.conparentid AND parent.confrelid=t.oid
    )
    UNION ALL
    -- A single view can reference multiple columns of the target.
    SELECT DISTINCT t.oid, r.ev_class, NULL::name
    FROM tables t
    JOIN pg_catalog.pg_depend d ON d.refobjid=t.oid
        AND d.refclassid='pg_catalog.pg_class'::regclass
        AND d.classid='pg_catalog.pg_rewrite'::regclass AND d.deptype='n'
    JOIN pg_catalog.pg_rewrite r ON r.oid=d.objid AND r.ev_type='1'
), objects AS (
    SELECT e.target, n.nspname AS schema_name, rel.relname AS object_name, e.constraint_name,
           CASE WHEN e.constraint_name IS NOT NULL THEN 'foreign_key'
                WHEN rel.relkind='m' THEN 'materialized_view' ELSE 'view' END AS kind,
           pg_catalog.has_schema_privilege(n.oid, 'USAGE') AS visible
    FROM edges e
    JOIN pg_catalog.pg_class rel ON rel.oid=e.dependent
    JOIN pg_catalog.pg_namespace n ON n.oid=rel.relnamespace
    WHERE e.constraint_name IS NOT NULL OR rel.relkind IN ('v', 'm')
), dependencies AS (
    SELECT target, pg_catalog.bool_or(NOT visible) AS partial,
           pg_catalog.json_agg(pg_catalog.json_build_object(
               'kind', kind, 'schema', schema_name, 'name', object_name, 'constraint', constraint_name
           ) ORDER BY kind COLLATE "C", schema_name, object_name, constraint_name)
               FILTER (WHERE visible) AS items
    FROM objects GROUP BY target
)
SELECT c."schema", c."table", c.nspname,
       CASE WHEN c.relkind='p' OR c.relhassubclass THEN 'partitioned_or_inherited'
            WHEN c.relkind<>'r' THEN 'unsupported'
            WHEN c.reltuples<0 THEN 'unknown'
            ELSE 'estimated' END,
       CASE WHEN c.relkind='r' AND NOT c.relhassubclass AND c.reltuples>=0
            THEN c.relpages::bigint * pg_catalog.current_setting('block_size')::bigint END,
       CASE WHEN c.relkind='r' AND NOT c.relhassubclass AND c.reltuples>=0
            THEN c.reltuples::bigint END,
       CASE WHEN c.relkind IN ('r','p') THEN COALESCE(d.items, '[]'::json) END,
       COALESCE(d.partial, false)
FROM targets c LEFT JOIN dependencies d ON d.target=c.oid`

func readTableStats(ctx context.Context, tx *sql.Tx, refs []domain.TableRef) (stats map[domain.TableRef]domain.TableStats, err error) {
	data, err := json.Marshal(refs)
	if err != nil {
		return nil, fmt.Errorf("encode table references: %w", err)
	}
	rows, err := tx.QueryContext(ctx, tableStatsSQL, string(data))
	if err != nil {
		return nil, fmt.Errorf("query table statistics and dependencies: %w", err)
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
		var dependencies []byte
		if err := rows.Scan(&ref.Schema, &ref.Table, &s.Schema, &s.State, &s.Bytes, &s.Rows,
			&dependencies, &s.DependenciesPartial); err != nil {
			return nil, fmt.Errorf("scan table statistics: %w", err)
		}
		if dependencies != nil {
			if err := json.Unmarshal(dependencies, &s.Dependencies); err != nil {
				return nil, fmt.Errorf("decode table dependencies: %w", err)
			}
		}
		stats[ref] = s
	}
	return stats, rows.Err()
}
