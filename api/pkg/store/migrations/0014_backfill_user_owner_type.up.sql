-- Users created on first OIDC login were stored with an empty type, while
-- keys minted for them over a bearer token carry owner_type 'user'. The
-- browser session loads the user from this row, so deleting (and so
-- regenerating) such a key was refused as not owned.
--
-- Everything those users created from the browser (sessions, apps,
-- knowledge, keys, ...) was stamped with the same empty owner_type, and
-- list queries filter on the owner's type. So every table with an
-- owner_type column is moved along with its owner, or those rows would
-- disappear once the owner reads as 'user'. Only rows whose owner is a
-- user are touched; org-owned and orphaned rows are left alone.
DO $$
DECLARE
    t record;
BEGIN
    IF to_regclass('users') IS NULL THEN
        RETURN;
    END IF;

    UPDATE users SET type = 'user' WHERE type IS NULL OR type = '';

    FOR t IN
        SELECT ot.table_name, o.column_name AS owner_column
        FROM information_schema.columns ot
        JOIN information_schema.columns o
          ON o.table_schema = ot.table_schema
         AND o.table_name = ot.table_name
         AND o.column_name IN ('owner', 'owner_id')
        JOIN information_schema.tables tb
          ON tb.table_schema = ot.table_schema
         AND tb.table_name = ot.table_name
         AND tb.table_type = 'BASE TABLE'
        WHERE ot.table_schema = current_schema()
          AND ot.column_name = 'owner_type'
    LOOP
        EXECUTE format(
            'UPDATE %I SET owner_type = %L '
            'WHERE (owner_type IS NULL OR owner_type = %L) '
            'AND %I IN (SELECT id FROM users)',
            t.table_name, 'user', '', t.owner_column);
    END LOOP;
END $$;
