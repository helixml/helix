-- Users created on first OIDC login were stored with an empty type, while
-- keys minted for them over a bearer token carry owner_type 'user'. The
-- browser session loads the user from this row, so deleting (and so
-- regenerating) such a key was refused as not owned. Keys minted under the
-- empty type are moved along with their owner so they stay listed.
DO $$
BEGIN
    IF to_regclass('users') IS NOT NULL THEN
        UPDATE users SET type = 'user' WHERE type IS NULL OR type = '';
    END IF;
    IF to_regclass('api_keys') IS NOT NULL AND to_regclass('users') IS NOT NULL THEN
        UPDATE api_keys SET owner_type = 'user'
        WHERE (owner_type IS NULL OR owner_type = '')
          AND owner IN (SELECT id FROM users);
    END IF;
END $$;
