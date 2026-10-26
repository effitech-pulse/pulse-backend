-- Run as administrator ONLY against the own pulse_ana03_bi database.
\set ON_ERROR_STOP on
DO $$ BEGIN
 IF current_database() <> 'pulse_ana03_bi' THEN
  RAISE EXCEPTION 'Only own pulse_ana03_bi is allowed';
 END IF;
END $$;
ALTER ROLE pulse_bi_reader SET default_transaction_read_only=on;
ALTER ROLE pulse_bi_reader SET statement_timeout='45s';
DO $$ DECLARE helper record; BEGIN
 FOR helper IN SELECT p.oid::regprocedure AS signature FROM pg_proc p
 JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname='pg_catalog'
 AND p.proname ~ '^(query|table|schema|database|cursor)_to_xml'
 LOOP EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC',helper.signature); END LOOP;
END $$;
