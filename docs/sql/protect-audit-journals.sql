-- Run in a dedicated owner session with search_path set to the intended
-- Holgut schema. Stop migration runners and review ownership first.
BEGIN;
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DO $upgrade$
DECLARE
    target_schema name := pg_catalog.current_schema();
    journal text;
    journal_name text;
    routine_name text;
BEGIN
    IF target_schema IS NULL OR pg_catalog.left(target_schema::text, 3) = 'pg_' OR target_schema = 'information_schema' THEN
        RAISE EXCEPTION 'Select the Holgut schema in search_path before installing audit guards';
    END IF;
    IF pg_catalog.to_regclass(pg_catalog.format('%I.holgut_migration_events', target_schema)) IS NULL THEN
        RAISE EXCEPTION 'Holgut migration events table not found in the current schema';
    END IF;

    FOREACH journal IN ARRAY ARRAY['holgut_migration_events', 'holgut_batch_events'] LOOP
        journal_name := pg_catalog.format('%I.%I', target_schema, journal);
        IF pg_catalog.to_regclass(journal_name) IS NULL THEN
            CONTINUE;
        END IF;
        routine_name := pg_catalog.format('%I.%I', target_schema, journal || '_reject_mutation');
        EXECUTE pg_catalog.format($ddl$
            CREATE OR REPLACE FUNCTION %s() RETURNS trigger
            LANGUAGE plpgsql SET search_path = pg_catalog
            AS $holgut$
            BEGIN
                RAISE EXCEPTION USING ERRCODE = '55000', MESSAGE = 'Holgut audit journal is append-only';
            END;
            $holgut$
        $ddl$, routine_name);
        EXECUTE pg_catalog.format(
            'CREATE OR REPLACE TRIGGER holgut_audit_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON %s
             FOR EACH STATEMENT EXECUTE FUNCTION %s()', journal_name, routine_name);
        EXECUTE pg_catalog.format(
            'ALTER TABLE %s ENABLE ALWAYS TRIGGER holgut_audit_append_only', journal_name);
    END LOOP;
END;
$upgrade$;

COMMIT;
