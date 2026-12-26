-- Retain provider IDs for historical usage and billing. Record the former
-- memberships before detaching the rows so the scheduler can rebuild them.
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_attribute
        WHERE attrelid = 'providers'::regclass AND attname = 'parent_provider_id' AND NOT attisdropped
    ) THEN
        RETURN;
    END IF;

    -- Migration 305 guards IQ results against concurrent administrator changes.
    -- Keep its revision counter and all surviving comparisons before dropping
    -- the parent column. Minimal installations without the trigger need no DDL.
    IF EXISTS (
        SELECT 1 FROM pg_trigger
        WHERE tgrelid = 'providers'::regclass AND tgname = 'pelican_candy_provider_revision'
    ) THEN
        DROP TRIGGER pelican_candy_provider_revision ON providers;
        CREATE TRIGGER pelican_candy_provider_revision
        BEFORE UPDATE OF credentials, proxy_id, platform, type, status, schedulable, deleted_at ON providers
        FOR EACH ROW WHEN (
            (OLD.credentials, OLD.proxy_id, OLD.platform, OLD.type, OLD.status, OLD.schedulable, OLD.deleted_at)
            IS DISTINCT FROM
            (NEW.credentials, NEW.proxy_id, NEW.platform, NEW.type, NEW.status, NEW.schedulable, NEW.deleted_at)
        )
        EXECUTE FUNCTION bump_pelican_candy_provider_revision();
    END IF;

    INSERT INTO scheduler_outbox (event_type, provider_id, payload)
    SELECT 'provider_changed', p.id,
           jsonb_build_object('group_ids', COALESCE(
               jsonb_agg(pg.group_id ORDER BY pg.group_id) FILTER (WHERE pg.group_id IS NOT NULL), '[]'::jsonb
           ))
    FROM providers p
    LEFT JOIN provider_groups pg ON pg.provider_id = p.id
    WHERE p.parent_provider_id IS NOT NULL AND p.quota_dimension = 'spark'
    GROUP BY p.id;

    DELETE FROM provider_groups pg USING providers p
    WHERE pg.provider_id = p.id AND p.parent_provider_id IS NOT NULL AND p.quota_dimension = 'spark';

    -- The results table cascades on plan deletion. Retain the original
    -- provider and plan IDs for audit while stopping probes and recovery.
    UPDATE scheduled_test_plans plan
    SET enabled = FALSE, auto_recover = FALSE, next_run_at = NULL, updated_at = NOW()
    FROM providers p
    WHERE plan.provider_id = p.id AND p.parent_provider_id IS NOT NULL AND p.quota_dimension = 'spark';

    UPDATE providers
    SET deleted_at = NOW(), updated_at = NOW(), schedulable = FALSE
    WHERE parent_provider_id IS NOT NULL AND quota_dimension = 'spark' AND deleted_at IS NULL;
END $$;

-- PostgreSQL drops the local foreign key, checks and indexes with the columns.
ALTER TABLE providers
    DROP COLUMN IF EXISTS parent_provider_id,
    DROP COLUMN IF EXISTS quota_dimension;
