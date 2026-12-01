-- The fork still uses this setting to settle eligible Fast usage at Standard
-- price. Retain existing values and supply the default when the column is absent.
ALTER TABLE pricing_configs
    ADD COLUMN IF NOT EXISTS free_openai_fast BOOLEAN NOT NULL DEFAULT FALSE;
