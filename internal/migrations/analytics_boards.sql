-- Additive dashboard storage; runtime data and existing tables are untouched.
SET LOCAL lock_timeout = '500ms';
CREATE TABLE IF NOT EXISTS analytics_board (
 id uuid PRIMARY KEY,
 namespace text NOT NULL CHECK (namespace IN ('account','legacy_workspace')),
 owner_account_id bigint REFERENCES auth_user(id) ON DELETE RESTRICT,
 definition jsonb NOT NULL,
 schema_version integer NOT NULL CHECK (schema_version=1),
 revision bigint NOT NULL CHECK (revision>0),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 deleted_at timestamptz,
 CHECK ((namespace='account' AND owner_account_id IS NOT NULL) OR
        (namespace='legacy_workspace' AND owner_account_id IS NULL)),
 CHECK (jsonb_typeof(definition)='object' AND
        definition ? 'schema_version' AND
        definition->'schema_version'=to_jsonb(schema_version) AND
        octet_length(definition::text)<=262144)
);
CREATE INDEX IF NOT EXISTS analytics_board_private_list
 ON analytics_board(owner_account_id,updated_at DESC,id DESC)
 WHERE namespace='account' AND deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS analytics_board_legacy_list
 ON analytics_board(updated_at DESC,id DESC)
 WHERE namespace='legacy_workspace' AND deleted_at IS NULL;
CREATE TABLE IF NOT EXISTS analytics_mutation (
 namespace text NOT NULL CHECK (namespace IN ('account','legacy_workspace')),
 actor_key text NOT NULL,
 request_id uuid NOT NULL,
 request_hash bytea NOT NULL CHECK (octet_length(request_hash)=32),
 board_id uuid NOT NULL REFERENCES analytics_board(id) ON DELETE RESTRICT,
 operation text NOT NULL CHECK (operation IN ('create','update','delete')),
 resulting_revision bigint NOT NULL CHECK (resulting_revision>0),
 receipt jsonb NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(namespace,actor_key,request_id),
 CHECK ((namespace='account' AND actor_key ~ '^account:[1-9][0-9]*$') OR
        (namespace='legacy_workspace' AND actor_key='shared')),
 CHECK (jsonb_typeof(receipt)='object' AND
        receipt ?& ARRAY['board_id','revision','created_at','updated_at','deleted'] AND
        receipt - ARRAY['board_id','revision','created_at','updated_at','deleted']='{}'::jsonb AND
        octet_length(receipt::text)<=1024)
);
CREATE INDEX IF NOT EXISTS analytics_mutation_board ON analytics_mutation(board_id);
INSERT INTO backend_schema_migration(version) VALUES(16) ON CONFLICT DO NOTHING;
