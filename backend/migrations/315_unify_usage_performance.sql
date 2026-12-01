-- Usage performance has one persistent owner. Adding a nullable JSON column and
-- renaming the old latency columns preserves historical values without rewriting rows.
-- Stop old application writers before applying this incompatible schema change.
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '30s';

-- Keep the original stream measurements available for reports and restore checks.
ALTER TABLE usage_logs RENAME COLUMN first_token_ms TO legacy_first_token_ms;
ALTER TABLE usage_logs ADD COLUMN timings JSONB;
ALTER TABLE ops_error_logs RENAME COLUMN time_to_first_token_ms TO legacy_time_to_first_token_ms;

-- Preserve the old metric definitions and values alongside the new aggregates.
ALTER TABLE ops_system_metrics RENAME COLUMN ttft_p50_ms TO legacy_ttft_p50_ms;
ALTER TABLE ops_system_metrics RENAME COLUMN ttft_p90_ms TO legacy_ttft_p90_ms;
ALTER TABLE ops_system_metrics RENAME COLUMN ttft_p95_ms TO legacy_ttft_p95_ms;
ALTER TABLE ops_system_metrics RENAME COLUMN ttft_p99_ms TO legacy_ttft_p99_ms;
ALTER TABLE ops_system_metrics RENAME COLUMN ttft_avg_ms TO legacy_ttft_avg_ms;
ALTER TABLE ops_system_metrics RENAME COLUMN ttft_max_ms TO legacy_ttft_max_ms;
ALTER TABLE ops_system_metrics
    ADD COLUMN ttft_p50_ms INT,
    ADD COLUMN ttft_p90_ms INT,
    ADD COLUMN ttft_p95_ms INT,
    ADD COLUMN ttft_p99_ms INT,
    ADD COLUMN ttft_avg_ms DOUBLE PRECISION,
    ADD COLUMN ttft_max_ms INT;

-- Preserve the old metric definitions and values alongside the new aggregates.
ALTER TABLE ops_metrics_hourly RENAME COLUMN ttft_p50_ms TO legacy_ttft_p50_ms;
ALTER TABLE ops_metrics_hourly RENAME COLUMN ttft_p90_ms TO legacy_ttft_p90_ms;
ALTER TABLE ops_metrics_hourly RENAME COLUMN ttft_p95_ms TO legacy_ttft_p95_ms;
ALTER TABLE ops_metrics_hourly RENAME COLUMN ttft_p99_ms TO legacy_ttft_p99_ms;
ALTER TABLE ops_metrics_hourly RENAME COLUMN ttft_avg_ms TO legacy_ttft_avg_ms;
ALTER TABLE ops_metrics_hourly RENAME COLUMN ttft_max_ms TO legacy_ttft_max_ms;
ALTER TABLE ops_metrics_hourly RENAME COLUMN ttft_sample_count TO legacy_ttft_sample_count;
ALTER TABLE ops_metrics_hourly
    ADD COLUMN ttft_p50_ms INT,
    ADD COLUMN ttft_p90_ms INT,
    ADD COLUMN ttft_p95_ms INT,
    ADD COLUMN ttft_p99_ms INT,
    ADD COLUMN ttft_avg_ms DOUBLE PRECISION,
    ADD COLUMN ttft_max_ms INT,
    ADD COLUMN ttft_sample_count BIGINT NOT NULL DEFAULT 0;

-- Preserve the old metric definitions and values alongside the new aggregates.
ALTER TABLE ops_metrics_daily RENAME COLUMN ttft_p50_ms TO legacy_ttft_p50_ms;
ALTER TABLE ops_metrics_daily RENAME COLUMN ttft_p90_ms TO legacy_ttft_p90_ms;
ALTER TABLE ops_metrics_daily RENAME COLUMN ttft_p95_ms TO legacy_ttft_p95_ms;
ALTER TABLE ops_metrics_daily RENAME COLUMN ttft_p99_ms TO legacy_ttft_p99_ms;
ALTER TABLE ops_metrics_daily RENAME COLUMN ttft_avg_ms TO legacy_ttft_avg_ms;
ALTER TABLE ops_metrics_daily RENAME COLUMN ttft_max_ms TO legacy_ttft_max_ms;
ALTER TABLE ops_metrics_daily RENAME COLUMN ttft_sample_count TO legacy_ttft_sample_count;
ALTER TABLE ops_metrics_daily
    ADD COLUMN ttft_p50_ms INT,
    ADD COLUMN ttft_p90_ms INT,
    ADD COLUMN ttft_p95_ms INT,
    ADD COLUMN ttft_p99_ms INT,
    ADD COLUMN ttft_avg_ms DOUBLE PRECISION,
    ADD COLUMN ttft_max_ms INT,
    ADD COLUMN ttft_sample_count BIGINT NOT NULL DEFAULT 0;

-- An existing global choice wins. The old semantic mode becomes first-event
-- observation, whose unified predicate deliberately includes lifecycle metadata.
INSERT INTO settings(key, value)
SELECT 'ttft_mode', CASE WHEN lower(trim(value)) = 'visible' THEN 'first_output' ELSE 'first_event' END
FROM settings WHERE key = 'openai_ttft_mode'
ON CONFLICT(key) DO NOTHING;
DELETE FROM settings WHERE key = 'openai_ttft_mode';
