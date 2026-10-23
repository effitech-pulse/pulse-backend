-- Synthetic fixtures only. Run against the separate pulse_bi_pilot database.
\set ON_ERROR_STOP on
CREATE SCHEMA IF NOT EXISTS pilot_source;
CREATE SCHEMA IF NOT EXISTS curated;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
REVOKE ALL ON SCHEMA pilot_source FROM PUBLIC;
CREATE TABLE IF NOT EXISTS pilot_source.telemetry (
 measured_at timestamptz NOT NULL, well_id bigint NOT NULL, well_number text NOT NULL,
 ngdu text NOT NULL, department text NOT NULL, fund_type text NOT NULL,
 frequency_hz double precision, motor_temperature_c double precision,
 intake_pressure_atm double precision, vibration_mm_s double precision, risk_pct double precision,
 PRIMARY KEY (well_id, measured_at)
);
INSERT INTO pilot_source.telemetry
SELECT ts, n, 'П-' || lpad(n::text,3,'0'),
 CASE WHEN n<=50 THEN 'НГДУ 900' ELSE 'НГДУ 901' END,
 CASE WHEN n<=50 THEN 'Цех 900' ELSE 'Цех 901' END, 'operational',
 CASE WHEN n%17=0 THEN 0 ELSE 48+(n%7)*0.5 END,
 65+(n%13)+extract(hour from ts)*0.3, 35+(n%11)*0.7,
 0.5+(n%8)*0.12, (n%10)*8.0
FROM generate_series(1,100) n
CROSS JOIN generate_series('2026-10-17 00:00+00'::timestamptz,'2026-10-23 23:00+00'::timestamptz,'1 hour'::interval) ts
ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS pilot_source.incidents (
 event_day date NOT NULL, well_id bigint NOT NULL, well_number text NOT NULL,
 ngdu text NOT NULL, department text NOT NULL, fund_type text NOT NULL,
 failure_type text NOT NULL, incident_count integer NOT NULL,
 PRIMARY KEY(well_id,event_day,failure_type)
);
INSERT INTO pilot_source.incidents
SELECT '2026-10-01'::date+(n%23),n,'П-'||lpad(n::text,3,'0'),
 CASE WHEN n<=50 THEN 'НГДУ 900' ELSE 'НГДУ 901' END,
 CASE WHEN n<=50 THEN 'Цех 900' ELSE 'Цех 901' END,'operational',
 CASE n%4 WHEN 0 THEN 'Парафин в НКТ' WHEN 1 THEN 'Отложения / засорение' WHEN 2 THEN 'Износ рабочих колёс' ELSE 'Потеря связи' END,1
FROM generate_series(1,100) n WHERE n%3=0
ON CONFLICT DO NOTHING;
CREATE OR REPLACE VIEW curated.telemetry_hourly WITH (security_barrier=true) AS SELECT * FROM pilot_source.telemetry;
CREATE OR REPLACE VIEW curated.incidents_aggregate WITH (security_barrier=true) AS SELECT * FROM pilot_source.incidents;
REVOKE ALL ON ALL TABLES IN SCHEMA pilot_source FROM pulse_bi_reader;
GRANT CONNECT ON DATABASE pulse_bi_pilot TO pulse_bi_reader;
GRANT USAGE ON SCHEMA curated TO pulse_bi_reader;
GRANT SELECT ON curated.telemetry_hourly, curated.incidents_aggregate TO pulse_bi_reader;
ALTER ROLE pulse_bi_reader SET default_transaction_read_only = on;
ALTER ROLE pulse_bi_reader SET statement_timeout = '45s';

-- Native chart RLS constrains the outer query. PostgreSQL XML helper functions
-- can execute nested SQL strings, so remove their PUBLIC execute rights in this
-- isolated BI database as a second barrier behind SQL_QUERY_MUTATOR.
DO $$
DECLARE helper record;
BEGIN
 FOR helper IN
  SELECT p.oid::regprocedure AS signature
  FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
  WHERE n.nspname='pg_catalog'
   AND p.proname ~ '^(query|table|schema|database|cursor)_to_xml'
 LOOP
  EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC', helper.signature);
 END LOOP;
END $$;
