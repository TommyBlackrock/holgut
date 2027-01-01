package postgres

import (
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Keep new journal creation in sync with docs/sql/protect-audit-journals.sql.
// Each table has its own helper so Batch creation does not require ownership
// of the existing migration event table or its trigger function.
func protectAuditDDL(schema, table string) string {
	const ddl = `
CREATE FUNCTION %[1]s() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog
AS $holgut$
BEGIN
    RAISE EXCEPTION USING ERRCODE = '55000', MESSAGE = 'Holgut audit journal is append-only';
END;
$holgut$;
CREATE TRIGGER holgut_audit_append_only BEFORE UPDATE OR DELETE OR TRUNCATE
ON %[2]s FOR EACH STATEMENT EXECUTE FUNCTION %[1]s();
ALTER TABLE %[2]s ENABLE ALWAYS TRIGGER holgut_audit_append_only;
`
	return fmt.Sprintf(ddl,
		pgx.Identifier{schema, table + "_reject_mutation"}.Sanitize(),
		pgx.Identifier{schema, table}.Sanitize())
}
