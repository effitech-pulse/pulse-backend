-- Паспорт только для явно запущенного synthetic seed; миграция не создаёт данные.
CREATE TABLE IF NOT EXISTS demo_seed_manifest (
 id boolean PRIMARY KEY DEFAULT true CHECK(id),
 fingerprint text NOT NULL,
 passport jsonb NOT NULL,
 measurements bigint NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO backend_schema_migration(version) VALUES(17) ON CONFLICT DO NOTHING;
