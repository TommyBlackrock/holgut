package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/TommyBlackrock/holgut/internal/domain"
)

// Preserve missing names and schemas without exposing relations behind a
// missing USAGE grant. Planner estimates don't open or scan the target tables.
const tableStatsSQL = `
WITH targets AS (
    SELECT requested."schema", requested."table", c.oid,
           c.relkind, c.relhassubclass, c.reltuples, c.relpages,
           n.oid IS NULL AS missing_schema,
           NOT pg_catalog.has_schema_privilege(n.oid,'USAGE') AS no_usage,
           NOT pg_catalog.has_schema_privilege(n.oid,'CREATE') AS no_create,
           pg_catalog.pg_has_role(n.nspowner,'USAGE') AS owns_schema,
           NOT pg_catalog.pg_has_role(c.relowner,'USAGE') AS not_owner,
           owner_table.relname AS index_table
    FROM pg_catalog.jsonb_to_recordset($1::jsonb) AS requested("schema" text, "table" text)
    LEFT JOIN pg_catalog.pg_namespace n ON n.nspname=requested."schema"::name
    LEFT JOIN pg_catalog.pg_class c ON c.relnamespace=n.oid AND c.relname=requested."table"::name
        AND pg_catalog.has_schema_privilege(n.oid,'USAGE')
    LEFT JOIN pg_catalog.pg_index ix ON ix.indexrelid=c.oid
    LEFT JOIN pg_catalog.pg_class owner_table ON owner_table.oid=ix.indrelid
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
SELECT c."schema", c."table",
       CASE WHEN c.relkind IN ('r','p') THEN 'table'
            WHEN c.relkind IN ('i','I') THEN 'index'
            WHEN c.relkind='m' THEN 'materialized_view'
            WHEN c.oid IS NOT NULL THEN 'other' ELSE '' END,
       COALESCE(c.index_table::text,''), c.missing_schema, COALESCE(c.no_usage,false),
       COALESCE(c.no_create,false), COALESCE(c.owns_schema,false), COALESCE(c.not_owner,false),
       CASE WHEN c.oid IS NULL THEN 'not_visible'
            WHEN c.relkind='p' OR c.relhassubclass THEN 'partitioned_or_inherited'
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
		if err := rows.Scan(&ref.Schema, &ref.Table, &s.Kind, &s.IndexTable, &s.MissingSchema,
			&s.NoUsage, &s.NoCreate, &s.OwnsSchema, &s.NotOwner, &s.State, &s.Bytes, &s.Rows,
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
