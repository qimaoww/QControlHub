package store

// Increment this whenever schemaSQL changes. migrate skips schemaSQL when the
// database already reports this version, so leaving the version unchanged can
// strand upgraded installations without newly added columns or constraints.
const currentSchemaVersion = 129

const schemaSQL = `
CREATE TABLE IF NOT EXISTS site_branding (
 id integer PRIMARY KEY CHECK (id=1),
 logo text NOT NULL DEFAULT '',
 revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
 updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO site_branding(id) VALUES(1) ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS panel_web_access (
 id integer PRIMARY KEY CHECK (id=1),
 node_ip_only boolean NOT NULL DEFAULT false,
 revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0)
);
INSERT INTO panel_web_access(id) VALUES(1) ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS account_traffic_orders (
 account_id text PRIMARY KEY,
 port_keys text[] NOT NULL DEFAULT '{}',
 revision bigint NOT NULL CHECK (revision > 0)
);
CREATE TABLE IF NOT EXISTS account_ui_preferences (
 account_id text PRIMARY KEY,
 choices jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(choices)='object' AND octet_length(choices::text)<=32768),
 revision bigint NOT NULL CHECK (revision > 0)
);
CREATE TABLE IF NOT EXISTS account_page_sizes (
 account_id text NOT NULL,
 page text NOT NULL CHECK (page IN ('nodes', 'traffic', 'tcp')),
 page_size integer NOT NULL CHECK (page_size IN (30, 50, 100, 200)),
 revision bigint NOT NULL CHECK (revision > 0),
 PRIMARY KEY(account_id,page)
);
CREATE TABLE IF NOT EXISTS account_node_views (
 account_id text PRIMARY KEY,
 view text NOT NULL CHECK (view IN ('cards', 'list')),
 revision bigint NOT NULL CHECK (revision > 0)
);
CREATE TABLE IF NOT EXISTS account_themes (
 account_id text PRIMARY KEY,
 theme_id text NOT NULL CHECK (theme_id IN ('classic', 'analytics')),
 revision bigint NOT NULL CHECK (revision > 0)
);
CREATE TABLE IF NOT EXISTS traffic_batch_requests (
 account_id text NOT NULL,
 request_id text NOT NULL,
 payload_hash text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(account_id,request_id)
);
CREATE TABLE IF NOT EXISTS traffic_batch_results (
 account_id text NOT NULL,
 request_id text NOT NULL,
 policy_id text NOT NULL,
 result jsonb NOT NULL,
 PRIMARY KEY(account_id,request_id,policy_id),
 FOREIGN KEY(account_id,request_id) REFERENCES traffic_batch_requests(account_id,request_id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS account_node_orders (
 account_id text PRIMARY KEY,
 node_ids text[] NOT NULL DEFAULT '{}',
 revision bigint NOT NULL CHECK (revision > 0)
);

CREATE TABLE IF NOT EXISTS agents (
    id text PRIMARY KEY,
    name varchar(100) NOT NULL,
    version varchar(100) NOT NULL DEFAULT '',
    os varchar(50) NOT NULL,
    arch varchar(50) NOT NULL,
    capabilities jsonb NOT NULL,
	features jsonb NOT NULL DEFAULT '[]'::jsonb,
    labels jsonb NOT NULL DEFAULT '{}'::jsonb,
	    runtime jsonb NOT NULL DEFAULT '{}'::jsonb,
    public_key bytea NOT NULL CHECK (octet_length(public_key) = 32),
    last_seen timestamptz NOT NULL,
    enrolled_at timestamptz NOT NULL,
    revoked_at timestamptz,
    admin_hidden boolean NOT NULL DEFAULT false
	);

	-- Agent-reported metrics live in agent_live_state. Keeping that snapshot in
	-- a narrow side table, and keeping the agents row free of it, is what lets
	-- both the per-second metrics push and the per-heartbeat liveness stamp
	-- update on-page: the previous layout rewrote a row of roughly 3 kB plus
	-- every index pointing at it, once per second per node, and never once
	-- qualified as a heap-only update.
	--
	-- observed_public_ip is assigned by the control plane from the
	-- authenticated WSS peer rather than reported by the Agent, so it is
	-- updated on its own schedule and cannot live inside the Agent's snapshot:
	-- a later push would have overwritten it.
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS observed_public_ip text NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN IF NOT EXISTS observed_public_ip_at timestamptz;
ALTER TABLE agents ADD COLUMN IF NOT EXISTS observed_public_ip_changed_at timestamptz;
	-- Only authenticated connection establishment writes this private or public
	-- peer address. Heartbeats and interface reports never grant panel access.
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS web_access_ip text NOT NULL DEFAULT '';
	CREATE INDEX IF NOT EXISTS agents_web_access_ip_idx ON agents(web_access_ip) WHERE revoked_at IS NULL;
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS owner_id text NOT NULL DEFAULT '';
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS sharing_revision bigint NOT NULL DEFAULT 1;
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS admin_hidden boolean NOT NULL DEFAULT false;
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS time_zone_mode varchar(16) NOT NULL DEFAULT 'auto';
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS time_zone varchar(128) NOT NULL DEFAULT '';
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS applied_time_zone varchar(128) NOT NULL DEFAULT '';
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS time_zone_status varchar(16) NOT NULL DEFAULT 'pending';
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS time_zone_error varchar(200) NOT NULL DEFAULT '';
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS time_zone_revision bigint NOT NULL DEFAULT 0;
	ALTER TABLE agents ADD COLUMN IF NOT EXISTS time_zone_auto_address_hash varchar(64) NOT NULL DEFAULT '';
	ALTER TABLE agents DROP CONSTRAINT IF EXISTS agents_time_zone_mode_check;
	ALTER TABLE agents ADD CONSTRAINT agents_time_zone_mode_check CHECK (time_zone_mode IN ('auto','custom'));
	ALTER TABLE agents DROP CONSTRAINT IF EXISTS agents_time_zone_status_check;
	ALTER TABLE agents ADD CONSTRAINT agents_time_zone_status_check CHECK (time_zone_status IN ('pending','applying','applied','failed','unsupported'));
	CREATE INDEX IF NOT EXISTS agents_owner_idx ON agents(owner_id);
	COMMENT ON COLUMN agents.observed_public_ip IS 'Public address the control plane observed for this Agent''s authenticated WSS session; written from the socket, never reported by the Agent.';
	COMMENT ON COLUMN agents.time_zone_auto_address_hash IS 'SHA-256 change detector for the selected trusted Agent public IP; never a stored IP address.';
	ALTER TABLE agents SET (fillfactor = 70);

-- Persist deletion cleanup independently of the HTTP request and process lifetime.
CREATE TABLE IF NOT EXISTS agent_deletion_jobs (
    agent_id text PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
    retry_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS agent_deletion_jobs_retry_idx ON agent_deletion_jobs(retry_at,agent_id);

CREATE TABLE IF NOT EXISTS agent_live_state (
    agent_id text PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
    metrics jsonb NOT NULL DEFAULT '{}'::jsonb,
    updated_at timestamptz NOT NULL DEFAULT now()
) WITH (fillfactor = 70);

CREATE TABLE IF NOT EXISTS core_log_batches (
    id text PRIMARY KEY,
    agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    received_at timestamptz NOT NULL
);

-- Keep global batch id deduplication. This second key also supplies retention
-- order and lets the FK check on marker deletion prune unrelated log days.
CREATE UNIQUE INDEX IF NOT EXISTS core_log_batches_received_id_idx ON core_log_batches(received_at,id);
DROP INDEX IF EXISTS core_log_batches_received_idx;

-- Kernel logs are partitioned by receive day. The retention window is
-- time-bounded, so dropping a partition replaces a bulk DELETE that has to
-- walk every index, and each partition's indexes stay small enough to remain
-- cached on the small instances this panel targets. The sequence is created
-- separately so it survives a table rebuild.
CREATE SEQUENCE IF NOT EXISTS core_logs_id_seq;

CREATE TABLE IF NOT EXISTS core_logs (
    id bigint NOT NULL DEFAULT nextval('core_logs_id_seq'),
    batch_id text NOT NULL,
    entry_index smallint NOT NULL CHECK (entry_index >= 0),
    agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    engine varchar(20) NOT NULL CHECK (engine IN ('mihomo','xray','sing-box','ss-rust')),
    level varchar(10) NOT NULL CHECK (level IN ('debug','info','warning','error','critical')),
    message text NOT NULL CHECK (octet_length(message) BETWEEN 1 AND 4096),
    logged_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    -- A partitioned table's unique constraints must include the partition key.
    PRIMARY KEY (id,received_at),
    CONSTRAINT core_logs_batch_received_fk FOREIGN KEY (batch_id,received_at)
        REFERENCES core_log_batches(id,received_at),
    UNIQUE (batch_id,entry_index,received_at)
) PARTITION BY RANGE (received_at);

ALTER TABLE core_logs ADD COLUMN IF NOT EXISTS instance_id text NOT NULL DEFAULT '';
ALTER TABLE core_logs ADD COLUMN IF NOT EXISTS service text NOT NULL DEFAULT '';
ALTER TABLE core_logs ADD COLUMN IF NOT EXISTS owner_id text NOT NULL DEFAULT '';
-- Historical rows lack an ownership snapshot, including formerly unassigned
-- nodes. This sentinel must never match an actual current node owner.
ALTER TABLE core_logs ADD COLUMN IF NOT EXISTS node_owner_id text NOT NULL DEFAULT 'unverified';
CREATE INDEX IF NOT EXISTS core_logs_instance_recent_idx ON core_logs(agent_id,engine,instance_id,node_owner_id,owner_id,id DESC)
 INCLUDE(level,message,logged_at,received_at,service);
-- Empty shared streams must not scan a busy main instance's covering index.
CREATE INDEX IF NOT EXISTS core_logs_shared_recent_idx ON core_logs(agent_id,engine,instance_id,node_owner_id,owner_id,id DESC)
 INCLUDE(level,message,logged_at,received_at,service) WHERE instance_id NOT IN ('main','');
CREATE TABLE IF NOT EXISTS core_log_source_states (
 agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
 engine text NOT NULL, instance_id text NOT NULL, status text NOT NULL, error text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(agent_id,engine,instance_id)
);
-- The transport that produced the status and the last line it delivered. They
-- are separate from status so a quiet source still carries evidence of life.
ALTER TABLE core_log_source_states ADD COLUMN IF NOT EXISTS source text NOT NULL DEFAULT '';
ALTER TABLE core_log_source_states ADD COLUMN IF NOT EXISTS last_at timestamptz;

-- Node windows require (agent_id,engine,id); fleet windows require (engine,id).
-- The node index cannot supply fleet recency order, especially for a quiet
-- engine: it otherwise scans/sorts history or reads the primary-key heap.
CREATE INDEX IF NOT EXISTS core_logs_agent_engine_covering_idx ON core_logs(agent_id,engine,id DESC)
    INCLUDE (level,message,logged_at,received_at,instance_id,service,owner_id,node_owner_id);
CREATE INDEX IF NOT EXISTS core_logs_engine_covering_idx ON core_logs(engine,id DESC)
    INCLUDE (agent_id,level,message,logged_at,received_at,instance_id,service,owner_id,node_owner_id);
CREATE INDEX IF NOT EXISTS core_logs_received_idx ON core_logs(received_at);

CREATE TABLE IF NOT EXISTS configs (
    id text PRIMARY KEY,
    agent_id text REFERENCES agents(id),
    name varchar(100) NOT NULL,
    description varchar(300) NOT NULL DEFAULT '',
    engine varchar(20) NOT NULL CHECK (engine IN ('mihomo','xray','sing-box','ss-rust')),
    content text NOT NULL CHECK (octet_length(content) <= 4194304),
    version integer NOT NULL CHECK (version > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    deleted_at timestamptz
);
ALTER TABLE configs DROP CONSTRAINT IF EXISTS configs_content_check;
ALTER TABLE configs ADD CONSTRAINT configs_content_check CHECK (octet_length(content) <= 4194304);

	ALTER TABLE configs ADD COLUMN IF NOT EXISTS agent_id text REFERENCES agents(id);
	ALTER TABLE configs ADD COLUMN IF NOT EXISTS owner_id text NOT NULL DEFAULT '';

	CREATE TABLE IF NOT EXISTS config_revisions (
	    config_id text NOT NULL REFERENCES configs(id),
	    version integer NOT NULL CHECK (version > 0),
	    agent_id text REFERENCES agents(id),
	    name varchar(100) NOT NULL,
	    description varchar(300) NOT NULL DEFAULT '',
	    engine varchar(20) NOT NULL CHECK (engine IN ('mihomo','xray','sing-box','ss-rust')),
	    content text NOT NULL CHECK (octet_length(content) <= 4194304),
	    created_at timestamptz NOT NULL,
	    PRIMARY KEY (config_id,version)
	);
	ALTER TABLE config_revisions DROP CONSTRAINT IF EXISTS config_revisions_content_check;
	ALTER TABLE config_revisions ADD CONSTRAINT config_revisions_content_check CHECK (octet_length(content) <= 4194304);

-- One compact encrypted listener projection per workspace. Never consume a
-- projection for an older version (restores and older writers may omit it).
CREATE TABLE IF NOT EXISTS config_forward_inventory (
 config_id text PRIMARY KEY,
 config_version integer NOT NULL,
 content text NOT NULL,
 FOREIGN KEY (config_id,config_version) REFERENCES config_revisions(config_id,version) ON DELETE CASCADE
);

-- A negative port match is only conclusive for the same revision. Old
-- writers update content and config_version but not the socket projection.
ALTER TABLE config_forward_inventory ADD COLUMN IF NOT EXISTS socket_version integer;
ALTER TABLE config_forward_inventory ADD COLUMN IF NOT EXISTS socket_ports integer[];

CREATE TABLE IF NOT EXISTS config_management_states (
 config_id text NOT NULL,
 config_version integer NOT NULL CHECK (config_version > 0),
 content text NOT NULL CHECK (octet_length(content) <= 1048576),
 PRIMARY KEY (config_id,config_version),
 FOREIGN KEY (config_id,config_version) REFERENCES config_revisions(config_id,version) ON DELETE CASCADE
);

	CREATE TABLE IF NOT EXISTS config_client_metadata (
	    config_id text NOT NULL,
	    config_version integer NOT NULL CHECK (config_version > 0),
	    profile_tag varchar(64) NOT NULL,
	    content text NOT NULL CHECK (octet_length(content) BETWEEN 1 AND 65536),
	    created_at timestamptz NOT NULL DEFAULT now(),
	    PRIMARY KEY (config_id,config_version,profile_tag),
	    FOREIGN KEY (config_id,config_version) REFERENCES config_revisions(config_id,version) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS config_client_metadata_config_idx
	    ON config_client_metadata(config_id,config_version);
	CREATE TABLE IF NOT EXISTS config_client_preferences (
	    config_id text NOT NULL REFERENCES configs(id) ON DELETE CASCADE,
	    label text NOT NULL,
	    value text NOT NULL,
	    PRIMARY KEY(config_id,label)
	);

	INSERT INTO config_revisions (config_id,version,agent_id,name,description,engine,content,created_at)
	SELECT id,version,agent_id,name,description,engine,content,updated_at FROM configs
	WHERE deleted_at IS NULL
	ON CONFLICT (config_id,version) DO NOTHING;

-- Shadowsocks Rust has no routing section. Keep its per-inbound mainland
-- policy in the control plane and deliver it to the Agent for a native ACL
-- plus nftables source enforcement, rather than polluting ssserver JSON.
CREATE TABLE IF NOT EXISTS mainland_access_policies (
    agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    engine varchar(20) NOT NULL CHECK (engine = 'ss-rust'),
    tag varchar(64) NOT NULL,
    kind varchar(64) NOT NULL DEFAULT '',
	    port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
	    config_version integer NOT NULL CHECK (config_version > 0),
    block_mainland_destination boolean NOT NULL DEFAULT false,
    block_mainland_source boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id,engine,tag,port)
);
CREATE INDEX IF NOT EXISTS mainland_access_policies_agent_idx
    ON mainland_access_policies(agent_id);
	ALTER TABLE mainland_access_policies ADD COLUMN IF NOT EXISTS config_version integer;
	UPDATE mainland_access_policies p SET config_version=c.version FROM configs c
	WHERE p.config_version IS NULL AND c.agent_id=p.agent_id AND c.engine=p.engine AND c.deleted_at IS NULL;
	DELETE FROM mainland_access_policies WHERE config_version IS NULL;
	ALTER TABLE mainland_access_policies ALTER COLUMN config_version SET NOT NULL;
	ALTER TABLE mainland_access_policies ADD COLUMN IF NOT EXISTS config_id text REFERENCES configs(id);
	UPDATE mainland_access_policies p SET config_id=c.id FROM configs c
	WHERE p.config_id IS NULL AND c.agent_id=p.agent_id AND c.engine=p.engine AND c.deleted_at IS NULL;
	DELETE FROM mainland_access_policies WHERE config_id IS NULL;
	ALTER TABLE mainland_access_policies ALTER COLUMN config_id SET NOT NULL;
	ALTER TABLE mainland_access_policies DROP CONSTRAINT IF EXISTS mainland_access_policies_pkey;
	ALTER TABLE mainland_access_policies ADD CONSTRAINT mainland_access_policies_pkey PRIMARY KEY (config_id,tag,port);

CREATE TABLE IF NOT EXISTS tasks (
    id text PRIMARY KEY,
    agent_id text REFERENCES agents(id),
    action varchar(20) NOT NULL CONSTRAINT tasks_action_check CHECK (action IN ('validate','deploy','import-existing','read-config','read-managed-config','start','stop','restart','status','install','uninstall','upgrade-agent','enable-bbr','disable-bbr','migrate-tls','check-nginx','update-nginx','check-caddy','update-caddy','configure-tcp','ip-quality','network-diagnostic','panel-failure')),
	    engine varchar(20) NOT NULL CONSTRAINT tasks_engine_check CHECK (engine IN ('mihomo','xray','sing-box','ss-rust') OR (action IN ('upgrade-agent','enable-bbr','disable-bbr','migrate-tls','check-nginx','update-nginx','check-caddy','update-caddy','configure-tcp','ip-quality','network-diagnostic','panel-failure') AND engine='')),
    config_id text REFERENCES configs(id),
    config_version integer,
	    config_content text,
	    mainland_access_policies jsonb NOT NULL DEFAULT '[]'::jsonb,
	    core_version varchar(64),
	    core_source varchar(32),
	    status varchar(20) NOT NULL CONSTRAINT tasks_status_check CHECK (status IN ('pending','running','succeeded','failed','canceled')),
	    attempt integer NOT NULL DEFAULT 0,
    output text,
    error text,
    created_at timestamptz NOT NULL,
    started_at timestamptz,
    finished_at timestamptz
);

ALTER TABLE agents ADD COLUMN IF NOT EXISTS managed_proxies jsonb;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS lease_id text;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS install_if_missing boolean NOT NULL DEFAULT false;
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_install_if_missing_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_install_if_missing_check CHECK (
	NOT install_if_missing OR (action IN ('validate','deploy') AND config_id IS NOT NULL AND config_version IS NOT NULL AND config_version > 0)
);
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS capability_transition boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS tasks_capability_transition_idx ON tasks(agent_id,engine,created_at DESC,id DESC) WHERE capability_transition;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS tcp_settings jsonb NOT NULL DEFAULT '{}'::jsonb;
	ALTER TABLE tasks ADD COLUMN IF NOT EXISTS core_version varchar(64);
	ALTER TABLE tasks ADD COLUMN IF NOT EXISTS core_source varchar(32);
	ALTER TABLE tasks ADD COLUMN IF NOT EXISTS mainland_access_policies jsonb NOT NULL DEFAULT '[]'::jsonb;
	DROP INDEX IF EXISTS tasks_latest_deployment_idx;
	ALTER TABLE tasks DROP COLUMN IF EXISTS simulated;
	ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_action_check;
	ALTER TABLE tasks ADD CONSTRAINT tasks_action_check CHECK (action IN ('validate','deploy','import-existing','read-config','read-managed-config','start','stop','restart','status','install','uninstall','upgrade-agent','enable-bbr','disable-bbr','migrate-tls','check-nginx','update-nginx','check-caddy','update-caddy','configure-tcp','ip-quality','network-diagnostic','panel-failure'));
	ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_status_check;
	ALTER TABLE tasks ADD CONSTRAINT tasks_status_check CHECK (status IN ('pending','running','succeeded','failed','canceled'));
	ALTER TABLE configs DROP CONSTRAINT IF EXISTS configs_engine_check;
	ALTER TABLE configs ADD CONSTRAINT configs_engine_check CHECK (engine IN ('mihomo','xray','sing-box','ss-rust'));
	ALTER TABLE config_revisions DROP CONSTRAINT IF EXISTS config_revisions_engine_check;
	ALTER TABLE config_revisions ADD CONSTRAINT config_revisions_engine_check CHECK (engine IN ('mihomo','xray','sing-box','ss-rust'));
	ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_engine_check;
	ALTER TABLE tasks ADD CONSTRAINT tasks_engine_check CHECK (engine IN ('mihomo','xray','sing-box','ss-rust') OR (action IN ('upgrade-agent','enable-bbr','disable-bbr','migrate-tls','check-nginx','update-nginx','check-caddy','update-caddy','configure-tcp','ip-quality','network-diagnostic','panel-failure') AND engine=''));

-- Large reports have their own lifetime (see ip_quality_history below).
-- Large provider payloads stay out of ordinary task/status polling.
CREATE TABLE IF NOT EXISTS tls_migrations (
 task_id text PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
 plan_id text NOT NULL, preview jsonb NOT NULL, execution jsonb NOT NULL,
 phase text NOT NULL DEFAULT '', result jsonb, UNIQUE(plan_id,task_id)
);
CREATE TABLE IF NOT EXISTS ip_quality_reports (
    task_id text PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
    result jsonb NOT NULL CHECK (jsonb_typeof(result)='object' AND octet_length(result::text)<=262144)
);
CREATE TABLE IF NOT EXISTS ip_quality_archives (
    task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    family integer NOT NULL CHECK (family IN (4,6)),
    sha256 text NOT NULL CHECK (length(sha256)=64),
    rendered_at timestamptz NOT NULL,
    content bytea NOT NULL CHECK (octet_length(content)>0 AND octet_length(content)<=2097152),
    PRIMARY KEY(task_id,family)
);
-- v65: the panel renders the archived image from the stored JSON, so an archive
-- no longer records an upstream report link and its timestamp is a render time.
DO $ip_quality_render$
BEGIN
    IF EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema=current_schema() AND table_name='ip_quality_archives' AND column_name='downloaded_at'
    ) THEN
        ALTER TABLE ip_quality_archives RENAME COLUMN downloaded_at TO rendered_at;
    END IF;
    ALTER TABLE ip_quality_archives ADD COLUMN IF NOT EXISTS rendered_at timestamptz NOT NULL DEFAULT now();
    ALTER TABLE ip_quality_archives DROP COLUMN IF EXISTS source_url;
END
$ip_quality_render$;
CREATE INDEX IF NOT EXISTS tasks_ip_quality_history_idx
    ON tasks(created_at DESC,agent_id,id DESC) WHERE action='ip-quality';
CREATE TABLE IF NOT EXISTS ip_quality_schedules (
    agent_id text PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
    owner_id text NOT NULL,
    enabled boolean NOT NULL DEFAULT false,
    next_run_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS ip_quality_options jsonb;
ALTER TABLE ip_quality_schedules ADD COLUMN IF NOT EXISTS options jsonb;
ALTER TABLE ip_quality_archives ADD COLUMN IF NOT EXISTS source_text text;
-- Existing archive URLs designate the first result of their family.
DO $ip_quality_options$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid='ip_quality_archives'::regclass
        AND attname='ordinal' AND NOT attisdropped) THEN
        ALTER TABLE ip_quality_archives ADD COLUMN ordinal integer NOT NULL DEFAULT 0 CHECK (ordinal>=0);
        ALTER TABLE ip_quality_archives DROP CONSTRAINT ip_quality_archives_pkey,
            ADD PRIMARY KEY(task_id,family,ordinal);
    END IF;
    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='ip_quality_reports'::regclass
        AND conname='ip_quality_reports_result_check') THEN
        -- All previously validated rows meet the stricter single-run limit.
        ALTER TABLE ip_quality_reports DROP CONSTRAINT ip_quality_reports_result_check,
            ADD CONSTRAINT ip_quality_reports_bounded CHECK (jsonb_typeof(result)='object' AND
            octet_length(result::text)<=CASE WHEN result->'options'->>'all_ips'='true'
                THEN 1572864 ELSE 262144 END) NOT VALID;
    END IF;
END
$ip_quality_options$;
CREATE INDEX IF NOT EXISTS ip_quality_schedules_due_idx
    ON ip_quality_schedules(next_run_at) WHERE enabled;

CREATE TABLE IF NOT EXISTS enrollment_tokens (
    id text PRIMARY KEY,
    name varchar(100) NOT NULL,
    token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
	    token_ciphertext text,
	    expires_at timestamptz,
	    max_uses integer NOT NULL CHECK (max_uses BETWEEN 0 AND 50),
	    used_count integer NOT NULL DEFAULT 0 CHECK (used_count >= 0),
	    reusable boolean NOT NULL DEFAULT false,
	    created_at timestamptz NOT NULL,
	    revoked_at timestamptz,
	    admin_hidden boolean NOT NULL DEFAULT false
);

ALTER TABLE enrollment_tokens ADD COLUMN IF NOT EXISTS reusable boolean NOT NULL DEFAULT false;
ALTER TABLE enrollment_tokens ADD COLUMN IF NOT EXISTS token_ciphertext text;
ALTER TABLE enrollment_tokens ALTER COLUMN expires_at DROP NOT NULL;
ALTER TABLE enrollment_tokens DROP CONSTRAINT IF EXISTS enrollment_tokens_max_uses_check;
ALTER TABLE enrollment_tokens ADD CONSTRAINT enrollment_tokens_max_uses_check CHECK (max_uses BETWEEN 0 AND 50);
ALTER TABLE enrollment_tokens ADD COLUMN IF NOT EXISTS agent_id text;
ALTER TABLE enrollment_tokens ADD COLUMN IF NOT EXISTS owner_id text NOT NULL DEFAULT '';
ALTER TABLE enrollment_tokens ADD COLUMN IF NOT EXISTS admin_hidden boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS enrollment_tokens_owner_idx ON enrollment_tokens(owner_id);
DROP INDEX IF EXISTS enrollment_tokens_reusable_name_unique_idx;

ALTER TABLE agents ADD COLUMN IF NOT EXISTS enrollment_id text;
ALTER TABLE agents ADD COLUMN IF NOT EXISTS presence_notification_state varchar(10) NOT NULL DEFAULT 'unknown';
ALTER TABLE agents DROP CONSTRAINT IF EXISTS agents_presence_notification_state_check;
ALTER TABLE agents ADD CONSTRAINT agents_presence_notification_state_check CHECK (presence_notification_state IN ('unknown','online','offline'));
ALTER TABLE agents DROP CONSTRAINT IF EXISTS agents_enrollment_id_fkey;
ALTER TABLE agents ADD CONSTRAINT agents_enrollment_id_fkey FOREIGN KEY (enrollment_id) REFERENCES enrollment_tokens(id) ON DELETE SET NULL;
CREATE UNIQUE INDEX IF NOT EXISTS agents_enrollment_id_unique_idx ON agents(enrollment_id) WHERE enrollment_id IS NOT NULL;

UPDATE enrollment_tokens AS token
SET agent_id=agent.id
FROM agents AS agent
WHERE agent.enrollment_id=token.id AND token.agent_id IS NULL;
ALTER TABLE enrollment_tokens DROP CONSTRAINT IF EXISTS enrollment_tokens_agent_id_fkey;
ALTER TABLE enrollment_tokens ADD CONSTRAINT enrollment_tokens_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES agents(id) ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS enrollment_tokens_agent_id_idx ON enrollment_tokens(agent_id,created_at DESC);
DROP INDEX IF EXISTS enrollment_tokens_reusable_unbound_name_unique_idx;
CREATE UNIQUE INDEX IF NOT EXISTS enrollment_tokens_owner_unbound_name_unique_idx ON enrollment_tokens(owner_id,lower(name)) WHERE reusable AND agent_id IS NULL;

CREATE TABLE IF NOT EXISTS agent_nonces (
    agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    nonce varchar(100) NOT NULL,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (agent_id, nonce)
);

CREATE TABLE IF NOT EXISTS panel_settings (
    id smallint PRIMARY KEY CHECK (id = 1),
    panel_name varchar(40) NOT NULL,
    panel_description varchar(120) NOT NULL DEFAULT '',
    task_page_size integer NOT NULL CHECK (task_page_size IN (50,100,500)),
    task_poll_interval_ms integer NOT NULL CHECK (task_poll_interval_ms IN (600,1000,2000,5000)),
	core_log_minimum_level varchar(10) NOT NULL DEFAULT 'debug' CHECK (core_log_minimum_level IN ('debug','info','warning','error','critical','off')),
    webhook_url varchar(500) NOT NULL DEFAULT '',
    komari_url varchar(500) NOT NULL DEFAULT '',
    komari_api_key varchar(500) NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL
);
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS webhook_url varchar(500) NOT NULL DEFAULT '';
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS komari_url varchar(500) NOT NULL DEFAULT '';
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS default_agent_engines jsonb;
ALTER TABLE agents ADD COLUMN IF NOT EXISTS supported_capabilities jsonb;
UPDATE agents SET supported_capabilities=capabilities WHERE supported_capabilities IS NULL;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS komari_api_key varchar(500) NOT NULL DEFAULT '';
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS core_log_minimum_level varchar(10) NOT NULL DEFAULT 'debug';
ALTER TABLE panel_settings DROP CONSTRAINT IF EXISTS panel_settings_core_log_minimum_level_check;
ALTER TABLE panel_settings ADD CONSTRAINT panel_settings_core_log_minimum_level_check CHECK (core_log_minimum_level IN ('debug','info','warning','error','critical','off'));
ALTER TABLE panel_settings DROP COLUMN IF EXISTS enrollment_ttl_minutes;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0);
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS time_zone varchar(32) NOT NULL DEFAULT 'browser';
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS time_display varchar(32) NOT NULL DEFAULT 'absolute-relative';
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS ui_font_scale integer NOT NULL DEFAULT 100;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS default_config_editor varchar(16) NOT NULL DEFAULT 'structured';
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS agent_heartbeat_interval_seconds integer NOT NULL DEFAULT 15;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS agent_metrics_interval_seconds integer NOT NULL DEFAULT 1;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS agent_offline_threshold_seconds integer NOT NULL DEFAULT 45;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS task_stale_timeout_seconds integer NOT NULL DEFAULT 120;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS install_task_stale_timeout_seconds integer NOT NULL DEFAULT 360;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS task_max_attempts integer NOT NULL DEFAULT 3;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS public_ip_probe_interval_seconds integer NOT NULL DEFAULT 300;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS core_log_retention_days integer NOT NULL DEFAULT 7;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS client_connection_retention_days integer NOT NULL DEFAULT 30 CHECK(client_connection_retention_days BETWEEN 0 AND 3650);
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS cnip_source jsonb;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS acme_email varchar(254) NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS cnip_source jsonb;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS agent_core_log_max_mib integer NOT NULL DEFAULT 16;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS agent_core_log_rotate_count integer NOT NULL DEFAULT 1;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS metric_retention_days integer NOT NULL DEFAULT 7;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS audit_retention_days integer NOT NULL DEFAULT 90;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS ip_quality_retention_days integer NOT NULL DEFAULT 0;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS tool_record_retention_days integer NOT NULL DEFAULT 0;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS task_retention_days integer NOT NULL DEFAULT 0;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS config_revision_retention integer NOT NULL DEFAULT 0;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS notify_task_failed boolean NOT NULL DEFAULT true;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS notify_agent_offline boolean NOT NULL DEFAULT true;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS notify_agent_online boolean NOT NULL DEFAULT true;
ALTER TABLE panel_settings ADD COLUMN IF NOT EXISTS notify_traffic_quota boolean NOT NULL DEFAULT true;
ALTER TABLE panel_settings DROP CONSTRAINT IF EXISTS panel_settings_operational_values_check;
ALTER TABLE panel_settings ADD CONSTRAINT panel_settings_operational_values_check CHECK (
    time_zone IN ('browser','Asia/Shanghai','UTC') AND
    time_display IN ('absolute-relative','absolute') AND
    ui_font_scale IN (90,100,110) AND
    default_config_editor IN ('structured','source') AND
    task_page_size IN (50,100,500) AND task_poll_interval_ms IN (600,1000,2000,5000) AND
    agent_heartbeat_interval_seconds IN (10,15,30) AND agent_metrics_interval_seconds IN (1,2,3,5,15,30) AND
    agent_offline_threshold_seconds IN (45,60,90,180) AND agent_offline_threshold_seconds >= agent_heartbeat_interval_seconds*3 AND
    task_stale_timeout_seconds IN (60,120,300,600) AND install_task_stale_timeout_seconds IN (180,360,600,900) AND
    task_max_attempts IN (1,3,5) AND public_ip_probe_interval_seconds IN (300,900,3600) AND
    core_log_retention_days IN (1,3,7,14,30) AND agent_core_log_max_mib IN (1,2,4,8,16,32,64,128) AND
    agent_core_log_rotate_count IN (0,1,2,3,5) AND metric_retention_days IN (7,14,30) AND
    audit_retention_days IN (0,30,90,180) AND task_retention_days IN (0,7,30,90,180) AND
    ip_quality_retention_days IN (0,7,14,30,90,180,365) AND tool_record_retention_days IN (0,7,14,30,90,180,365) AND
    config_revision_retention IN (0,50,100)
);

CREATE TABLE IF NOT EXISTS panel_users (
    id text PRIMARY KEY,
    username varchar(64) NOT NULL,
    display_name varchar(100) NOT NULL DEFAULT '',
    role varchar(20) NOT NULL CHECK (role IN ('admin','user')),
    permissions jsonb NOT NULL DEFAULT '[]'::jsonb,
    password_hash varchar(100) NOT NULL,
    disabled boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    last_login_at timestamptz
);
ALTER TABLE panel_users DROP CONSTRAINT IF EXISTS panel_users_role_check;
ALTER TABLE panel_users ADD COLUMN IF NOT EXISTS permissions jsonb NOT NULL DEFAULT '[]'::jsonb;
UPDATE panel_users SET permissions = CASE role
    WHEN 'admin' THEN '[]'::jsonb
    WHEN 'operator' THEN '["overview.read","agents.read","deployments.read","client-access.read","catalogs.read","agent-config.read","agent-config.write","configs.read","configs.write","tasks.read","tasks.execute","settings.read","audit.read","metrics.read","core-logs.read","templates.read","templates.write"]'::jsonb
    WHEN 'auditor' THEN '["overview.read","agents.read","deployments.read","tasks.read","audit.read","metrics.read","core-logs.read"]'::jsonb
    WHEN 'readonly' THEN '["overview.read","agents.read","deployments.read","client-access.read","catalogs.read","agent-config.read","configs.read","tasks.read","settings.read","audit.read","metrics.read","core-logs.read","templates.read"]'::jsonb
    ELSE permissions END
    WHERE role IN ('operator','auditor','readonly');
UPDATE panel_users SET role='user' WHERE role IN ('operator','auditor','readonly');
ALTER TABLE panel_users ADD CONSTRAINT panel_users_role_check CHECK (role IN ('admin','user'));
CREATE UNIQUE INDEX IF NOT EXISTS panel_users_username_unique_idx ON panel_users(lower(username));
CREATE INDEX IF NOT EXISTS panel_users_status_idx ON panel_users(disabled,username);
ALTER TABLE panel_users ADD COLUMN IF NOT EXISTS agent_isolation boolean NOT NULL DEFAULT false;
ALTER TABLE panel_users ADD COLUMN IF NOT EXISTS auth_revision bigint NOT NULL DEFAULT 1;
CREATE TABLE IF NOT EXISTS user_panel_settings (
    owner_id text PRIMARY KEY,
    content text NOT NULL,
    runtime jsonb NOT NULL DEFAULT '{}'::jsonb,
    revision bigint NOT NULL DEFAULT 1,
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS user_substore_settings (
    owner_id text PRIMARY KEY,
    endpoint_ciphertext text NOT NULL,
    backend_key text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE panel_users ADD COLUMN IF NOT EXISTS agent_access_revision bigint NOT NULL DEFAULT 1;
CREATE TABLE IF NOT EXISTS agent_shares (
	id text PRIMARY KEY,
	user_id text NOT NULL REFERENCES panel_users(id),
	agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	enabled boolean NOT NULL DEFAULT true,
	limit_bytes bigint NOT NULL DEFAULT 0 CHECK (limit_bytes>=0),
	used_bytes bigint NOT NULL DEFAULT 0 CHECK (used_bytes>=0),
	created_at timestamptz NOT NULL DEFAULT now(),
	updated_at timestamptz NOT NULL DEFAULT now(),
	UNIQUE (user_id,agent_id)
);
CREATE INDEX IF NOT EXISTS agent_shares_agent_idx ON agent_shares(agent_id);
ALTER TABLE agent_shares ADD COLUMN IF NOT EXISTS status varchar(10) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','accepted','rejected'));
ALTER TABLE agent_shares ADD COLUMN IF NOT EXISTS invitation_revision bigint NOT NULL DEFAULT 1 CHECK (invitation_revision>0);
ALTER TABLE agent_shares ADD COLUMN IF NOT EXISTS engines text[] NOT NULL DEFAULT '{}'
	CHECK (engines <@ ARRAY['mihomo','xray','sing-box','ss-rust']::text[] AND cardinality(engines)<=4 AND array_position(engines,NULL) IS NULL);
ALTER TABLE agent_shares ADD COLUMN IF NOT EXISTS ports_unrestricted boolean NOT NULL DEFAULT false;
ALTER TABLE agent_shares ADD COLUMN IF NOT EXISTS proxy_ingresses jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE agent_shares ADD COLUMN IF NOT EXISTS proxy_ingress_revision bigint NOT NULL DEFAULT 1 CHECK(proxy_ingress_revision>0);
ALTER TABLE agent_shares ADD COLUMN IF NOT EXISTS proxy_ingress_applied_revision bigint NOT NULL DEFAULT 0;
ALTER TABLE agent_shares ADD COLUMN IF NOT EXISTS proxy_ingress_applied_revoked boolean NOT NULL DEFAULT false;
ALTER TABLE agent_shares ADD COLUMN IF NOT EXISTS proxy_ingress_error varchar(500) NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS agent_share_ports (
	agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
	share_id text NOT NULL REFERENCES agent_shares(id) ON DELETE CASCADE,
	PRIMARY KEY (agent_id,port)
);
CREATE INDEX IF NOT EXISTS agent_share_ports_share_idx ON agent_share_ports(share_id);

INSERT INTO panel_settings (
    id,panel_name,panel_description,task_page_size,task_poll_interval_ms,updated_at
) VALUES (1,'QControlHub','可信远程编排',100,600,now())
ON CONFLICT (id) DO NOTHING;

-- agents_active_seen_idx was retired in v50. It was built on last_seen, which
-- changes on every heartbeat, so it forced every liveness update to rewrite an
-- index entry it could never benefit from: no update touching last_seen can be
-- a heap-only update while such an index exists. The panel reads it for an
-- online count over a table with one row per node, which a sequential scan
-- answers at least as cheaply.
CREATE UNIQUE INDEX IF NOT EXISTS agents_public_key_unique_idx ON agents(public_key);
	CREATE INDEX IF NOT EXISTS configs_active_updated_idx ON configs(updated_at DESC) WHERE deleted_at IS NULL;
	DROP INDEX IF EXISTS configs_agent_engine_unique_idx;
	CREATE UNIQUE INDEX IF NOT EXISTS configs_agent_engine_owner_unique_idx ON configs(agent_id,engine,owner_id) WHERE agent_id IS NOT NULL AND deleted_at IS NULL;
	CREATE INDEX IF NOT EXISTS configs_owner_updated_idx ON configs(owner_id,updated_at DESC) WHERE deleted_at IS NULL;
	CREATE INDEX IF NOT EXISTS config_revisions_recent_idx ON config_revisions(config_id,version DESC);
CREATE INDEX IF NOT EXISTS tasks_agent_queue_idx ON tasks(agent_id, status, created_at);
CREATE INDEX IF NOT EXISTS tasks_created_idx ON tasks(created_at DESC);
-- Old probes keep their original retention links, but no longer occupy the
-- task window. New probes have no task row at all.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS legacy_topology_probe boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS tasks_foreground_idx ON tasks(created_at DESC,id DESC) WHERE NOT legacy_topology_probe;
CREATE INDEX IF NOT EXISTS tasks_status_created_idx ON tasks(status,created_at DESC);
CREATE INDEX IF NOT EXISTS tasks_agent_created_idx ON tasks(agent_id,created_at DESC);
CREATE INDEX IF NOT EXISTS tasks_system_tcp_recent_idx ON tasks(agent_id,created_at DESC,id DESC) WHERE action IN ('enable-bbr','disable-bbr','configure-tcp');
CREATE INDEX IF NOT EXISTS tasks_retention_idx ON tasks((COALESCE(finished_at,created_at))) WHERE status IN ('succeeded','failed','canceled');
CREATE INDEX IF NOT EXISTS tasks_latest_deployment_idx ON tasks(agent_id,engine,finished_at DESC) WHERE action IN ('deploy','import-existing') AND status='succeeded';
CREATE UNIQUE INDEX IF NOT EXISTS tasks_one_running_per_agent_idx ON tasks(agent_id) WHERE status='running';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS owner_id text NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS shared_traffic_id text NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS shared_instance boolean NOT NULL DEFAULT false;
CREATE TABLE IF NOT EXISTS agent_host_port_observations (
 agent_id text PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
 task_id text NOT NULL,
 observed_at timestamptz NOT NULL,
 ports integer[] NOT NULL
);
CREATE TABLE IF NOT EXISTS agent_engine_ownership (
	agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	engine varchar(20) NOT NULL,
	owner_id text NOT NULL,
	config_id text NOT NULL,
	config_version integer NOT NULL,
	running boolean NOT NULL DEFAULT true,
	updated_at timestamptz NOT NULL,
	PRIMARY KEY (agent_id,engine)
);
CREATE TABLE IF NOT EXISTS agent_shared_instance_ownership (
	agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	engine varchar(20) NOT NULL,
	share_id text NOT NULL REFERENCES agent_shares(id) ON DELETE CASCADE,
	owner_id text NOT NULL,
	config_id text NOT NULL,
	config_version integer NOT NULL,
	running boolean NOT NULL DEFAULT true,
	uncertain boolean NOT NULL DEFAULT false,
	config_uncertain boolean NOT NULL DEFAULT false,
	traffic_settled boolean NOT NULL DEFAULT false,
	updated_at timestamptz NOT NULL,
	PRIMARY KEY (agent_id,engine,share_id)
);
ALTER TABLE agent_shared_instance_ownership ADD COLUMN IF NOT EXISTS service_status text NOT NULL DEFAULT 'unknown';
ALTER TABLE agent_shared_instance_ownership ADD COLUMN IF NOT EXISTS status_reason text NOT NULL DEFAULT '';
ALTER TABLE agent_shared_instance_ownership ADD COLUMN IF NOT EXISTS observed_at timestamptz;
ALTER TABLE agent_shared_instance_ownership ADD COLUMN IF NOT EXISTS sampled_at timestamptz;
ALTER TABLE agent_shared_instance_ownership ADD COLUMN IF NOT EXISTS last_task_id text NOT NULL DEFAULT '';
ALTER TABLE agent_shared_instance_ownership ADD COLUMN IF NOT EXISTS applied_task_id text NOT NULL DEFAULT '';
ALTER TABLE agent_shared_instance_ownership ADD COLUMN IF NOT EXISTS applied_proxy_ingresses jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE agent_shared_instance_ownership ADD COLUMN IF NOT EXISTS deployed_at timestamptz;
CREATE INDEX IF NOT EXISTS shared_instances_owner_idx ON agent_shared_instance_ownership(owner_id,agent_id,engine);
CREATE INDEX IF NOT EXISTS tasks_instance_recent_idx ON tasks(agent_id,engine,shared_traffic_id,created_at DESC) WHERE shared_instance;
ALTER TABLE agent_engine_ownership ADD COLUMN IF NOT EXISTS uncertain boolean NOT NULL DEFAULT false;
ALTER TABLE agent_engine_ownership ADD COLUMN IF NOT EXISTS config_uncertain boolean NOT NULL DEFAULT false;
ALTER TABLE agent_engine_ownership ADD COLUMN IF NOT EXISTS traffic_settled boolean NOT NULL DEFAULT false;
INSERT INTO agent_engine_ownership(agent_id,engine,owner_id,config_id,config_version,running,uncertain,config_uncertain,updated_at)
SELECT latest.agent_id,latest.engine,COALESCE(c.owner_id,deployed.owner_id,latest.owner_id),
	COALESCE(deployed.config_id,latest.config_id,''),COALESCE(deployed.config_version,latest.config_version,0),
	NOT(latest.action IN ('stop','uninstall') AND latest.status='succeeded'),
	latest.status<>'succeeded',
	EXISTS(
		SELECT 1 FROM tasks failed WHERE failed.agent_id=latest.agent_id AND failed.engine=latest.engine
			AND NOT failed.shared_instance AND failed.action IN ('deploy','import-existing') AND failed.status<>'succeeded'
			AND failed.started_at IS NOT NULL AND failed.started_at>COALESCE(deployed.finished_at,'-infinity'::timestamptz)),
	COALESCE(latest.finished_at,latest.started_at,latest.created_at)
FROM (SELECT DISTINCT ON(agent_id,engine) *
	FROM tasks WHERE NOT shared_instance AND action IN ('deploy','import-existing','start','restart','stop','uninstall')
		AND (started_at IS NOT NULL OR status='succeeded')
	ORDER BY agent_id,engine,COALESCE(started_at,finished_at,created_at) DESC,created_at DESC,id DESC) latest
LEFT JOIN LATERAL (
	SELECT owner_id,config_id,config_version,finished_at FROM tasks
	WHERE agent_id=latest.agent_id AND engine=latest.engine AND action IN ('deploy','import-existing')
		AND NOT shared_instance AND status='succeeded' AND config_id IS NOT NULL AND finished_at IS NOT NULL
	ORDER BY finished_at DESC,id DESC LIMIT 1
) deployed ON true
LEFT JOIN configs c ON c.id=COALESCE(deployed.config_id,latest.config_id)
ON CONFLICT(agent_id,engine) DO NOTHING;
-- A lifecycle attempt can be uncertain while the previous applied revision is
-- still the traffic baseline. Never infer confirmation from a claimed task.
ALTER TABLE agent_engine_ownership ADD COLUMN IF NOT EXISTS traffic_config_confirmed boolean NOT NULL DEFAULT false;
ALTER TABLE agent_shared_instance_ownership ADD COLUMN IF NOT EXISTS traffic_config_confirmed boolean NOT NULL DEFAULT false;
UPDATE agent_engine_ownership state SET traffic_config_confirmed=true
WHERE NOT traffic_config_confirmed AND config_id<>'' AND config_version>0 AND
 (NOT config_uncertain OR EXISTS(SELECT 1 FROM tasks t WHERE t.agent_id=state.agent_id AND t.engine=state.engine
  AND NOT t.shared_instance AND t.config_id=state.config_id AND t.config_version=state.config_version
  AND t.action IN ('deploy','import-existing') AND t.status='succeeded' AND t.finished_at IS NOT NULL));
UPDATE agent_shared_instance_ownership state SET traffic_config_confirmed=true
WHERE NOT traffic_config_confirmed AND config_id<>'' AND config_version>0 AND
 (NOT config_uncertain OR applied_task_id<>'' OR EXISTS(SELECT 1 FROM tasks t WHERE t.agent_id=state.agent_id AND t.engine=state.engine
  AND t.shared_instance AND t.shared_traffic_id=state.share_id AND t.config_id=state.config_id AND t.config_version=state.config_version
  AND t.action='deploy' AND t.status='succeeded' AND t.finished_at IS NOT NULL));
CREATE INDEX IF NOT EXISTS tasks_owner_created_idx ON tasks(owner_id,created_at DESC);
CREATE INDEX IF NOT EXISTS tasks_owner_foreground_idx ON tasks(owner_id,created_at DESC,id DESC) WHERE NOT legacy_topology_probe;
CREATE TABLE IF NOT EXISTS metric_samples (
    agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    sampled_at timestamptz NOT NULL,
    cpu_percent real NOT NULL,
    memory_percent real NOT NULL DEFAULT 0,
    rx_rate_bps bigint NOT NULL DEFAULT 0 CHECK (rx_rate_bps >= 0),
    tx_rate_bps bigint NOT NULL DEFAULT 0 CHECK (tx_rate_bps >= 0),
    PRIMARY KEY (agent_id, sampled_at)
);
ALTER TABLE metric_samples
    ADD COLUMN IF NOT EXISTS cpu_cores integer,
    ADD COLUMN IF NOT EXISTS cpu_available boolean,
    ADD COLUMN IF NOT EXISTS memory_available boolean,
    ADD COLUMN IF NOT EXISTS memory_used_bytes bigint,
    ADD COLUMN IF NOT EXISTS memory_total_bytes bigint,
    ADD COLUMN IF NOT EXISTS disk_used_bytes bigint,
    ADD COLUMN IF NOT EXISTS disk_total_bytes bigint,
    ADD COLUMN IF NOT EXISTS network_rate_available boolean,
    ADD COLUMN IF NOT EXISTS network_rx_bytes bigint,
    ADD COLUMN IF NOT EXISTS network_tx_bytes bigint;
CREATE INDEX IF NOT EXISTS metric_samples_recent_idx ON metric_samples(agent_id, sampled_at DESC);
CREATE INDEX IF NOT EXISTS metric_samples_retention_idx ON metric_samples(sampled_at);

CREATE TABLE IF NOT EXISTS port_traffic_policies (
    id text PRIMARY KEY,
    agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    name varchar(100) NOT NULL,
    engine varchar(20) NOT NULL CHECK (engine IN ('mihomo','xray','sing-box','ss-rust')),
    port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    protocol varchar(8) NOT NULL CHECK (protocol IN ('tcp','udp','both')),
    cycle varchar(8) NOT NULL CHECK (cycle IN ('monthly','yearly')),
    cycle_anchor date NOT NULL,
	limit_bytes bigint NOT NULL CHECK (limit_bytes >= 0),
	auto_block boolean NOT NULL DEFAULT true,
	quota_enabled boolean NOT NULL DEFAULT true,
	monitoring_enabled boolean NOT NULL DEFAULT true,
	discovered boolean NOT NULL DEFAULT false,
	traffic_history_initialized boolean NOT NULL DEFAULT false,
    reset_generation bigint NOT NULL DEFAULT 1 CHECK (reset_generation > 0),
    received_bytes bigint NOT NULL DEFAULT 0 CHECK (received_bytes >= 0),
    sent_bytes bigint NOT NULL DEFAULT 0 CHECK (sent_bytes >= 0),
	reported_received_bytes bigint NOT NULL DEFAULT 0 CHECK (reported_received_bytes >= 0),
	reported_sent_bytes bigint NOT NULL DEFAULT 0 CHECK (reported_sent_bytes >= 0),
    used_bytes bigint NOT NULL DEFAULT 0 CHECK (used_bytes >= 0),
    receive_bps bigint NOT NULL DEFAULT 0 CHECK (receive_bps >= 0),
    send_bps bigint NOT NULL DEFAULT 0 CHECK (send_bps >= 0),
    period_start timestamptz,
    period_end timestamptz,
    blocked boolean NOT NULL DEFAULT false,
    enforcement_available boolean NOT NULL DEFAULT false,
    enforcement_error varchar(500) NOT NULL DEFAULT '',
    last_reported_at timestamptz,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    UNIQUE (agent_id,port)
);
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS auto_block boolean NOT NULL DEFAULT true;
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS quota_enabled boolean NOT NULL DEFAULT true;
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS monitoring_enabled boolean NOT NULL DEFAULT true;
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS discovered boolean NOT NULL DEFAULT false;
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS metadata_managed boolean NOT NULL DEFAULT false;
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS share_id text REFERENCES agent_shares(id);
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS share_used_bytes bigint NOT NULL DEFAULT 0 CHECK (share_used_bytes >= 0);
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS share_generation bigint NOT NULL DEFAULT 0 CHECK (share_generation >= 0);
CREATE INDEX IF NOT EXISTS port_traffic_share_idx ON port_traffic_policies(share_id) WHERE share_id IS NOT NULL;
ALTER TABLE port_traffic_policies DROP CONSTRAINT IF EXISTS port_traffic_policies_limit_bytes_check;
ALTER TABLE port_traffic_policies ADD CONSTRAINT port_traffic_policies_limit_bytes_check CHECK (limit_bytes >= 0);
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS traffic_history_initialized boolean NOT NULL DEFAULT false;
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS last_collected_at timestamptz;
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS counter_epoch varchar(32) NOT NULL DEFAULT '';
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS reported_lifetime_received_bytes bigint NOT NULL DEFAULT 0 CHECK (reported_lifetime_received_bytes >= 0);
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS reported_lifetime_sent_bytes bigint NOT NULL DEFAULT 0 CHECK (reported_lifetime_sent_bytes >= 0);
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS accounting jsonb;
CREATE TABLE IF NOT EXISTS port_traffic_daily_accounting (
  policy_id text NOT NULL REFERENCES port_traffic_policies(id) ON DELETE CASCADE,
  reset_generation bigint NOT NULL,
  usage_date date NOT NULL,
  source varchar(16) NOT NULL CHECK (source IN ('listener','core-api','nft-dual')),
  received_bytes bigint NOT NULL CHECK (received_bytes >= 0),
  sent_bytes bigint NOT NULL CHECK (sent_bytes >= 0),
  PRIMARY KEY (policy_id,reset_generation,usage_date,source)
);
ALTER TABLE port_traffic_daily_accounting ADD COLUMN IF NOT EXISTS undated_since date;
ALTER TABLE port_traffic_daily_accounting ADD COLUMN IF NOT EXISTS undated_received_bytes bigint NOT NULL DEFAULT 0 CHECK (undated_received_bytes >= 0);
ALTER TABLE port_traffic_daily_accounting ADD COLUMN IF NOT EXISTS undated_sent_bytes bigint NOT NULL DEFAULT 0 CHECK (undated_sent_bytes >= 0);
CREATE TABLE IF NOT EXISTS port_traffic_accounting_epochs (
  policy_id text NOT NULL REFERENCES port_traffic_policies(id) ON DELETE CASCADE,
  reset_generation bigint NOT NULL,
  counter_epoch varchar(32) NOT NULL,
  accounting jsonb NOT NULL,
  lifetime_received_bytes bigint NOT NULL CHECK (lifetime_received_bytes >= 0),
  lifetime_sent_bytes bigint NOT NULL CHECK (lifetime_sent_bytes >= 0),
  first_collected_at timestamptz NOT NULL,
  last_collected_at timestamptz NOT NULL,
  PRIMARY KEY (policy_id,reset_generation,counter_epoch)
);
-- Attribution history survives port removal, just like daily_usage. Keep
-- node ownership independently so explicit node deletion still clears it.
ALTER TABLE port_traffic_daily_accounting ADD COLUMN IF NOT EXISTS agent_id text REFERENCES agents(id) ON DELETE CASCADE;
ALTER TABLE port_traffic_accounting_epochs ADD COLUMN IF NOT EXISTS agent_id text REFERENCES agents(id) ON DELETE CASCADE;
UPDATE port_traffic_daily_accounting h SET agent_id=p.agent_id FROM port_traffic_policies p WHERE h.policy_id=p.id AND h.agent_id IS NULL;
UPDATE port_traffic_accounting_epochs h SET agent_id=p.agent_id FROM port_traffic_policies p WHERE h.policy_id=p.id AND h.agent_id IS NULL;
ALTER TABLE port_traffic_daily_accounting ALTER COLUMN agent_id SET NOT NULL;
ALTER TABLE port_traffic_accounting_epochs ALTER COLUMN agent_id SET NOT NULL;
ALTER TABLE port_traffic_daily_accounting DROP CONSTRAINT IF EXISTS port_traffic_daily_accounting_policy_id_fkey;
ALTER TABLE port_traffic_accounting_epochs DROP CONSTRAINT IF EXISTS port_traffic_accounting_epochs_policy_id_fkey;
CREATE INDEX IF NOT EXISTS port_traffic_daily_accounting_agent_idx ON port_traffic_daily_accounting(agent_id);
CREATE INDEX IF NOT EXISTS port_traffic_accounting_epochs_agent_idx ON port_traffic_accounting_epochs(agent_id);
-- Version 44 did not retain listener-only epochs. Seed its current confirmed
-- baseline before another epoch can replace the policy's latest pointer.
INSERT INTO port_traffic_accounting_epochs(policy_id,agent_id,reset_generation,counter_epoch,accounting,
  lifetime_received_bytes,lifetime_sent_bytes,first_collected_at,last_collected_at)
SELECT id,agent_id,reset_generation,counter_epoch,COALESCE(accounting,'{"source":"listener"}'::jsonb),
  reported_lifetime_received_bytes,reported_lifetime_sent_bytes,last_collected_at,last_collected_at
FROM port_traffic_policies WHERE counter_epoch<>'' AND last_collected_at IS NOT NULL
ON CONFLICT (policy_id,reset_generation,counter_epoch) DO NOTHING;
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS quota_notification_generation bigint NOT NULL DEFAULT 0;
ALTER TABLE port_traffic_policies DROP CONSTRAINT IF EXISTS port_traffic_policies_quota_notification_generation_check;
ALTER TABLE port_traffic_policies ADD CONSTRAINT port_traffic_policies_quota_notification_generation_check CHECK (quota_notification_generation >= 0);
DO $traffic_baselines$
DECLARE
    add_reported_received boolean;
    add_reported_sent boolean;
BEGIN
    SELECT NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema=current_schema() AND table_name='port_traffic_policies' AND column_name='reported_received_bytes'
    ) INTO add_reported_received;
    SELECT NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema=current_schema() AND table_name='port_traffic_policies' AND column_name='reported_sent_bytes'
    ) INTO add_reported_sent;

    ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS reported_received_bytes bigint NOT NULL DEFAULT 0;
    ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS reported_sent_bytes bigint NOT NULL DEFAULT 0;
    IF add_reported_received THEN
        UPDATE port_traffic_policies SET reported_received_bytes=received_bytes;
    END IF;
    IF add_reported_sent THEN
        UPDATE port_traffic_policies SET reported_sent_bytes=sent_bytes;
    END IF;
END
$traffic_baselines$;
ALTER TABLE port_traffic_policies DROP CONSTRAINT IF EXISTS port_traffic_policies_reported_received_bytes_check;
ALTER TABLE port_traffic_policies ADD CONSTRAINT port_traffic_policies_reported_received_bytes_check CHECK (reported_received_bytes >= 0);
ALTER TABLE port_traffic_policies DROP CONSTRAINT IF EXISTS port_traffic_policies_reported_sent_bytes_check;
ALTER TABLE port_traffic_policies ADD CONSTRAINT port_traffic_policies_reported_sent_bytes_check CHECK (reported_sent_bytes >= 0);
-- port_traffic_policies_agent_idx was retired in v51: it duplicated the
-- leading columns of the (agent_id, port) unique constraint, which serves the
-- same lookups, while being maintained on every policy write for zero scans.

CREATE TABLE IF NOT EXISTS port_traffic_daily_usage (
	policy_id text NOT NULL,
	reset_generation bigint NOT NULL CHECK (reset_generation > 0),
	usage_date date NOT NULL,
	agent_id text NOT NULL,
	name varchar(100) NOT NULL,
	engine varchar(20) NOT NULL CHECK (engine IN ('mihomo','xray','sing-box','ss-rust')),
	port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
	protocol varchar(8) NOT NULL CHECK (protocol IN ('tcp','udp','both')),
	received_bytes bigint NOT NULL DEFAULT 0 CHECK (received_bytes >= 0),
	sent_bytes bigint NOT NULL DEFAULT 0 CHECK (sent_bytes >= 0),
	used_bytes bigint NOT NULL DEFAULT 0 CHECK (used_bytes >= 0),
	peak_receive_bps bigint NOT NULL DEFAULT 0 CHECK (peak_receive_bps >= 0),
	peak_send_bps bigint NOT NULL DEFAULT 0 CHECK (peak_send_bps >= 0),
	sample_count bigint NOT NULL DEFAULT 0 CHECK (sample_count >= 0),
	first_reported_at timestamptz NOT NULL,
	last_reported_at timestamptz NOT NULL,
	PRIMARY KEY (policy_id,reset_generation,usage_date)
);
ALTER TABLE port_traffic_daily_usage ADD COLUMN IF NOT EXISTS undated_since date;
ALTER TABLE port_traffic_daily_usage ADD COLUMN IF NOT EXISTS undated_received_bytes bigint NOT NULL DEFAULT 0 CHECK (undated_received_bytes >= 0);
ALTER TABLE port_traffic_daily_usage ADD COLUMN IF NOT EXISTS undated_sent_bytes bigint NOT NULL DEFAULT 0 CHECK (undated_sent_bytes >= 0);
ALTER TABLE port_traffic_daily_usage ADD COLUMN IF NOT EXISTS month_undated_received_bytes bigint NOT NULL DEFAULT 0 CHECK (month_undated_received_bytes >= 0);
ALTER TABLE port_traffic_daily_usage ADD COLUMN IF NOT EXISTS month_undated_sent_bytes bigint NOT NULL DEFAULT 0 CHECK (month_undated_sent_bytes >= 0);
ALTER TABLE port_traffic_daily_usage ADD COLUMN IF NOT EXISTS peak_sampled boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS port_traffic_daily_agent_date_idx ON port_traffic_daily_usage(agent_id,usage_date,port);
CREATE INDEX IF NOT EXISTS port_traffic_daily_policy_date_idx ON port_traffic_daily_usage(policy_id,usage_date);
CREATE INDEX IF NOT EXISTS port_traffic_daily_date_idx ON port_traffic_daily_usage(usage_date,agent_id);

-- A row is both the work item and the coverage marker. Never cache grants or
-- current attribution: the dashboard intersects the saved contributions with
-- the currently confirmed policies. A missing or pending row reads through.
CREATE TABLE IF NOT EXISTS port_traffic_rollup_days (
 usage_date date NOT NULL, agent_id text NOT NULL, totals jsonb, contributions jsonb,
 PRIMARY KEY(usage_date,agent_id), CHECK ((totals IS NULL)=(contributions IS NULL))
);
CREATE INDEX IF NOT EXISTS port_traffic_rollup_pending ON port_traffic_rollup_days(usage_date,agent_id) WHERE totals IS NULL;
-- Transition tables coalesce a batch of ports into a single invalidation per
-- node/day. ON CONFLICT also synchronizes with a builder holding the row lock.
CREATE OR REPLACE FUNCTION dirty_traffic_rollup_days() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO port_traffic_rollup_days AS d(usage_date,agent_id)
 SELECT DISTINCT usage_date,agent_id FROM changed ORDER BY 1,2
 ON CONFLICT(usage_date,agent_id) DO UPDATE SET totals=NULL,contributions=NULL WHERE d.totals IS NOT NULL;
 RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER traffic_rollup_insert AFTER INSERT ON port_traffic_daily_usage
 REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION dirty_traffic_rollup_days();
CREATE OR REPLACE TRIGGER traffic_rollup_delete AFTER DELETE ON port_traffic_daily_usage
 REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION dirty_traffic_rollup_days();
CREATE OR REPLACE TRIGGER traffic_rollup_old AFTER UPDATE ON port_traffic_daily_usage
 REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION dirty_traffic_rollup_days();
CREATE OR REPLACE TRIGGER traffic_rollup_new AFTER UPDATE ON port_traffic_daily_usage
 REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION dirty_traffic_rollup_days();
INSERT INTO port_traffic_rollup_days(usage_date,agent_id)
 SELECT DISTINCT usage_date,agent_id FROM port_traffic_daily_usage ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS substore_sync_settings (
	id smallint PRIMARY KEY CHECK (id = 1),
	endpoint_ciphertext text NOT NULL,
	subscription_name varchar(100) NOT NULL,
	integration_id text NOT NULL,
	last_synced_at timestamptz,
	last_sync_status varchar(10) NOT NULL DEFAULT 'never' CHECK (last_sync_status IN ('never','success','failed')),
	last_sync_error varchar(500) NOT NULL DEFAULT '',
	updated_at timestamptz NOT NULL
);
ALTER TABLE substore_sync_settings ADD COLUMN IF NOT EXISTS backend_key text NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS substore_sync_targets (
	id text PRIMARY KEY,
	display_name varchar(100) NOT NULL,
	subscription_name varchar(100) NOT NULL UNIQUE,
	integration_id text NOT NULL UNIQUE,
	sync_mode varchar(12) NOT NULL DEFAULT 'managed' CHECK (sync_mode IN ('incremental','managed')),
	last_synced_at timestamptz,
	last_sync_status varchar(10) NOT NULL DEFAULT 'never' CHECK (last_sync_status IN ('never','success','failed')),
	last_sync_error varchar(500) NOT NULL DEFAULT '',
	created_at timestamptz NOT NULL,
	updated_at timestamptz NOT NULL
);
ALTER TABLE substore_sync_targets ADD COLUMN IF NOT EXISTS display_name varchar(100);
ALTER TABLE substore_sync_targets ADD COLUMN IF NOT EXISTS sync_mode varchar(12) NOT NULL DEFAULT 'managed';
ALTER TABLE substore_sync_targets ADD COLUMN IF NOT EXISTS owner_id text NOT NULL DEFAULT '';
ALTER TABLE substore_sync_targets ADD COLUMN IF NOT EXISTS backend_key text NOT NULL DEFAULT '';
ALTER TABLE substore_sync_targets DROP CONSTRAINT IF EXISTS substore_sync_targets_subscription_name_key;
ALTER TABLE substore_sync_targets DROP CONSTRAINT IF EXISTS substore_sync_targets_integration_id_key;
CREATE UNIQUE INDEX IF NOT EXISTS substore_sync_targets_owner_name_idx ON substore_sync_targets(owner_id,subscription_name);
CREATE UNIQUE INDEX IF NOT EXISTS substore_sync_targets_backend_name_idx ON substore_sync_targets(backend_key,subscription_name) WHERE backend_key<>'';
CREATE UNIQUE INDEX IF NOT EXISTS substore_sync_targets_owner_integration_idx ON substore_sync_targets(owner_id,integration_id);
CREATE UNIQUE INDEX IF NOT EXISTS substore_sync_targets_backend_integration_idx ON substore_sync_targets(backend_key,integration_id) WHERE backend_key<>'';
ALTER TABLE substore_sync_targets ADD COLUMN IF NOT EXISTS sync_format varchar(8) NOT NULL DEFAULT 'url' CHECK (sync_format IN ('url','mihomo'));
ALTER TABLE substore_sync_targets DROP CONSTRAINT IF EXISTS substore_sync_targets_sync_mode_check;
ALTER TABLE substore_sync_targets ADD CONSTRAINT substore_sync_targets_sync_mode_check CHECK (sync_mode IN ('incremental','managed'));
UPDATE substore_sync_targets SET display_name=subscription_name WHERE display_name IS NULL;
ALTER TABLE substore_sync_targets ALTER COLUMN display_name SET NOT NULL;
DROP INDEX IF EXISTS substore_sync_targets_display_name_idx;
CREATE UNIQUE INDEX IF NOT EXISTS substore_sync_targets_owner_display_name_idx ON substore_sync_targets(owner_id,display_name);
CREATE TABLE IF NOT EXISTS substore_sync_items (
	target_id text NOT NULL REFERENCES substore_sync_targets(id) ON DELETE CASCADE,
	agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
	engine varchar(20) NOT NULL CHECK (engine IN ('mihomo','xray','sing-box','ss-rust')),
	profile_tag text NOT NULL CHECK (octet_length(profile_tag) BETWEEN 1 AND 800),
	custom_name text NOT NULL CHECK (octet_length(custom_name) BETWEEN 1 AND 400),
	address_mode varchar(8) NOT NULL DEFAULT 'auto' CHECK (address_mode IN ('auto','ipv4','ipv6','both')),
	created_at timestamptz NOT NULL,
	updated_at timestamptz NOT NULL,
	PRIMARY KEY (target_id,agent_id,engine,profile_tag)
);
ALTER TABLE substore_sync_items ADD COLUMN IF NOT EXISTS target_id text;
ALTER TABLE substore_sync_items ADD COLUMN IF NOT EXISTS config_id text NOT NULL DEFAULT '';
ALTER TABLE substore_sync_items ADD COLUMN IF NOT EXISTS address_mode varchar(8) NOT NULL DEFAULT 'auto';
ALTER TABLE substore_sync_items DROP CONSTRAINT IF EXISTS substore_sync_items_address_mode_check;
ALTER TABLE substore_sync_items ADD CONSTRAINT substore_sync_items_address_mode_check CHECK (address_mode IN ('auto','ipv4','ipv6','both'));
UPDATE substore_sync_items
SET target_id=(SELECT id FROM substore_sync_targets ORDER BY created_at,id LIMIT 1)
WHERE target_id IS NULL;
ALTER TABLE substore_sync_items ALTER COLUMN target_id SET NOT NULL;
ALTER TABLE substore_sync_items DROP CONSTRAINT IF EXISTS substore_sync_items_pkey;
ALTER TABLE substore_sync_items ADD CONSTRAINT substore_sync_items_pkey PRIMARY KEY (target_id,agent_id,engine,profile_tag);
DO $substore_target_fk$
BEGIN
	IF NOT EXISTS (
		SELECT 1 FROM pg_constraint
		WHERE conrelid='substore_sync_items'::regclass AND conname='substore_sync_items_target_id_fkey'
	) THEN
		ALTER TABLE substore_sync_items ADD CONSTRAINT substore_sync_items_target_id_fkey
			FOREIGN KEY (target_id) REFERENCES substore_sync_targets(id) ON DELETE CASCADE;
	END IF;
END
$substore_target_fk$;
DROP INDEX IF EXISTS substore_sync_items_created_idx;
CREATE INDEX substore_sync_items_created_idx ON substore_sync_items(target_id,created_at,agent_id);

-- Agent deletion is intentionally a soft revocation, so foreign-key cascades
-- do not run. Remove traffic rows left by versions that did not clean them in
-- DeleteAgent; otherwise revoked nodes survive as orphan cards indefinitely.
DELETE FROM port_traffic_daily_usage
WHERE agent_id IN (SELECT id FROM agents WHERE revoked_at IS NOT NULL);
DELETE FROM port_traffic_daily_accounting
WHERE agent_id IN (SELECT id FROM agents WHERE revoked_at IS NOT NULL);
DELETE FROM port_traffic_accounting_epochs
WHERE agent_id IN (SELECT id FROM agents WHERE revoked_at IS NOT NULL);
DELETE FROM port_traffic_policies
WHERE agent_id IN (SELECT id FROM agents WHERE revoked_at IS NOT NULL);
DELETE FROM substore_sync_items
WHERE agent_id IN (SELECT id FROM agents WHERE revoked_at IS NOT NULL);

CREATE TABLE IF NOT EXISTS audit_logs (
    id bigserial PRIMARY KEY,
    acted_at timestamptz NOT NULL DEFAULT now(),
    actor varchar(40) NOT NULL DEFAULT 'admin',
    action varchar(40) NOT NULL,
    target text NOT NULL DEFAULT '',
    detail text NOT NULL DEFAULT '',
    remote_ip varchar(64) NOT NULL DEFAULT ''
);
ALTER TABLE audit_logs ADD COLUMN IF NOT EXISTS owner_id text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS audit_logs_owner_recent_idx ON audit_logs(owner_id,acted_at DESC);
CREATE INDEX IF NOT EXISTS audit_logs_recent_idx ON audit_logs(acted_at DESC);CREATE TABLE IF NOT EXISTS config_templates ( id text PRIMARY KEY, name varchar(100) NOT NULL, engine varchar(20) NOT NULL CHECK (engine IN ('mihomo','xray','sing-box','ss-rust')), content text NOT NULL CHECK (octet_length(content) <= 4194304), created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL ); CREATE INDEX IF NOT EXISTS config_templates_recent_idx ON config_templates(updated_at DESC);
ALTER TABLE config_templates ADD COLUMN IF NOT EXISTS owner_id text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS config_templates_owner_updated_idx ON config_templates(owner_id,updated_at DESC);
CREATE INDEX IF NOT EXISTS enrollment_tokens_active_idx ON enrollment_tokens(expires_at) WHERE revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS agent_nonces_expiry_idx ON agent_nonces(expires_at);

-- Traffic accounting rewrites the same few rows on every agent report (roughly
-- once per second per policy), and the daily rollups are upserted far more often
-- than they are read. At the default fillfactor of 100 every new row version
-- lands at the end of a page, so the page splits as soon as it fills, dead
-- versions are only marked reusable, and the tables grow without bound. A live
-- instance showed 25 policy rows occupying 2.4 MB with 94.6% of that free space.
-- Reserving room per page lets these hot updates stay on-page as heap-only
-- tuples, which is what keeps the storage bounded.
ALTER TABLE port_traffic_policies SET (fillfactor = 75);
ALTER TABLE port_traffic_daily_usage SET (fillfactor = 85);
ALTER TABLE port_traffic_daily_accounting SET (fillfactor = 85);
ALTER TABLE port_traffic_accounting_epochs SET (fillfactor = 85);

-- Connection observations are durable on the panel only. Minute buckets
-- coalesce repeated log observations without pretending they are new sessions.
CREATE TABLE IF NOT EXISTS client_connection_sources (
 agent_id text PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
 updated_at timestamptz NOT NULL,
 status text NOT NULL CHECK(status IN ('ok','partial','unavailable')),
 detail text NOT NULL DEFAULT '',
 source text NOT NULL DEFAULT 'agent',
 truncated boolean NOT NULL DEFAULT false
);
CREATE TABLE IF NOT EXISTS client_connections (
 id bigserial PRIMARY KEY,
 source text NOT NULL DEFAULT 'agent',
 agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
 bucket timestamptz NOT NULL,
 engine text NOT NULL,
 protocol text NOT NULL,
 inbound text NOT NULL,
 transport text NOT NULL CHECK(transport IN ('','tcp','udp')),
 client_ip inet NOT NULL,
 client_port integer NOT NULL CHECK(client_port BETWEEN 1 AND 65535),
 local_ip inet NOT NULL,
 local_port integer NOT NULL CHECK(local_port BETWEEN 0 AND 65535),
 first_seen timestamptz NOT NULL,
 last_seen timestamptz NOT NULL,
 UNIQUE(agent_id,bucket,engine,protocol,inbound,transport,client_ip,client_port,local_ip,local_port)
);
CREATE INDEX IF NOT EXISTS client_connections_time_idx ON client_connections(bucket);
CREATE INDEX IF NOT EXISTS client_connections_agent_time_idx ON client_connections(agent_id,bucket DESC);
CREATE INDEX IF NOT EXISTS client_connections_ip_time_idx ON client_connections(client_ip,bucket DESC);
ALTER TABLE client_connections ADD COLUMN IF NOT EXISTS inbound_port integer CHECK(inbound_port BETWEEN 0 AND 65535);
CREATE INDEX IF NOT EXISTS client_connections_missing_port_idx ON client_connections(id) WHERE inbound_port IS NULL;

-- A finite, resumable scan of logs retained before log-derived ingestion began.
CREATE TABLE IF NOT EXISTS client_connection_log_backfill (
 id integer PRIMARY KEY CHECK(id=1),
 last_id bigint NOT NULL DEFAULT 0,
 upper_id bigint NOT NULL
);

CREATE TABLE IF NOT EXISTS client_connection_locations (
 client_ip inet PRIMARY KEY,
 country_code varchar(2) NOT NULL DEFAULT '',
 country varchar(200) NOT NULL DEFAULT '',
 province varchar(100) NOT NULL DEFAULT '',
 retry_after timestamptz NOT NULL
);

-- Journal rows are visible atomically with their observations. Use the
-- top-level transaction ID with pg_visible_in_snapshot, since sequence order
-- by itself cannot tell whether an earlier transaction has committed.
CREATE TABLE IF NOT EXISTS client_connection_journal (
 xid xid8 NOT NULL, agent_id text NOT NULL, engine text NOT NULL, client_ip inet NOT NULL,
 day date NOT NULL, changed_at timestamptz NOT NULL DEFAULT statement_timestamp(),
 PRIMARY KEY(xid,agent_id,engine,client_ip,day)
);
CREATE INDEX IF NOT EXISTS client_connection_journal_expiry_idx ON client_connection_journal(changed_at);
CREATE TABLE IF NOT EXISTS client_connection_journal_floor (
 id integer PRIMARY KEY CHECK(id=1), xid xid8 NOT NULL
);
INSERT INTO client_connection_journal_floor VALUES(1,'0') ON CONFLICT DO NOTHING;
CREATE INDEX IF NOT EXISTS client_connections_group_time_idx ON client_connections(agent_id,engine,client_ip,bucket);

-- Only authority changes update this guard; heartbeats and log ingestion
-- never take the revision row lock. Detect changes across the response read.
CREATE TABLE IF NOT EXISTS client_connection_authority (
 id integer PRIMARY KEY CHECK(id=1), revision bigint NOT NULL, installation uuid NOT NULL
);
INSERT INTO client_connection_authority VALUES(1,1,gen_random_uuid()) ON CONFLICT DO NOTHING;
CREATE OR REPLACE FUNCTION track_client_connection_authority() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 UPDATE client_connection_authority SET revision=revision+1 WHERE id=1;
 RETURN NULL;
END $$;
DROP TRIGGER IF EXISTS client_connection_agent_added_or_removed ON agents;
CREATE TRIGGER client_connection_agent_added_or_removed AFTER INSERT OR DELETE ON agents
 FOR EACH STATEMENT EXECUTE FUNCTION track_client_connection_authority();
DROP TRIGGER IF EXISTS client_connection_agent_authority ON agents;
CREATE TRIGGER client_connection_agent_authority AFTER UPDATE OF name,owner_id,admin_hidden,revoked_at ON agents
 FOR EACH ROW WHEN ((OLD.name,OLD.owner_id,OLD.admin_hidden,OLD.revoked_at)
   IS DISTINCT FROM (NEW.name,NEW.owner_id,NEW.admin_hidden,NEW.revoked_at))
 EXECUTE FUNCTION track_client_connection_authority();

CREATE TABLE IF NOT EXISTS client_connection_history_cache (
 key text PRIMARY KEY, snapshot pg_snapshot NOT NULL, generation text NOT NULL, updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS client_connection_history_cache_expiry_idx ON client_connection_history_cache(updated_at);
CREATE TABLE IF NOT EXISTS client_connection_history_groups (
 cache_key text NOT NULL REFERENCES client_connection_history_cache(key) ON DELETE CASCADE,
 group_key text NOT NULL, data jsonb NOT NULL, PRIMARY KEY(cache_key,group_key)
);
-- A pending day reads through to observations. Retained data is discovered
-- one indexed day at a time, outside the schema migration.
CREATE TABLE IF NOT EXISTS client_connection_rollup_scan (
 id integer PRIMARY KEY CHECK(id=1), next_day timestamptz NOT NULL
);
CREATE TABLE IF NOT EXISTS client_connection_rollup_days (
 agent_id text NOT NULL, day timestamptz NOT NULL, state text NOT NULL DEFAULT 'pending'
 CHECK(state IN ('pending','ready','raw')), PRIMARY KEY(agent_id,day)
);
CREATE INDEX IF NOT EXISTS client_connection_rollup_pending ON client_connection_rollup_days(day,agent_id) WHERE state='pending';
CREATE TABLE IF NOT EXISTS client_connection_rollup_masks (
 agent_id text NOT NULL, day timestamptz NOT NULL, engine text NOT NULL, client_ip inet NOT NULL,
 protocol text NOT NULL,inbound text NOT NULL,transport text NOT NULL,local_ip inet NOT NULL,local_port integer NOT NULL,
 port integer NOT NULL,block integer NOT NULL,mask bit varying NOT NULL,
 id bigint NOT NULL,first_seen timestamptz NOT NULL,last_seen timestamptz NOT NULL,
 FOREIGN KEY(agent_id,day) REFERENCES client_connection_rollup_days(agent_id,day) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS client_connection_rollup_masks_day ON client_connection_rollup_masks(agent_id,day,engine,client_ip);
CREATE TABLE IF NOT EXISTS client_connection_rollup_times (
 agent_id text NOT NULL,day timestamptz NOT NULL,engine text NOT NULL,client_ip inet NOT NULL,
 grain text NOT NULL,minutes smallint[] NOT NULL,flows bigint[] NOT NULL,
 PRIMARY KEY(agent_id,day,engine,client_ip,grain),
 FOREIGN KEY(agent_id,day) REFERENCES client_connection_rollup_days(agent_id,day) ON DELETE CASCADE
);
-- A rolling 24h view almost never contains a full UTC day. Keep exact
-- membership for just the recent closed hours; day rollups remain independent.
CREATE TABLE IF NOT EXISTS client_connection_rollup_hours (
 agent_id text NOT NULL, hour_start timestamptz NOT NULL, state text NOT NULL DEFAULT 'pending'
 CHECK(state IN ('pending','ready','raw')), PRIMARY KEY(agent_id,hour_start)
);
CREATE INDEX IF NOT EXISTS client_connection_hour_expiry ON client_connection_rollup_hours(hour_start,agent_id);
CREATE INDEX IF NOT EXISTS client_connection_hour_pending ON client_connection_rollup_hours(hour_start,agent_id) WHERE state='pending';
CREATE TABLE IF NOT EXISTS client_connection_hour_masks (
 agent_id text NOT NULL, hour_start timestamptz NOT NULL, engine text NOT NULL, client_ip inet NOT NULL,
 protocol text NOT NULL,inbound text NOT NULL,transport text NOT NULL,local_ip inet NOT NULL,local_port integer NOT NULL,
 port integer NOT NULL,block integer NOT NULL,mask bit varying NOT NULL,
 id bigint NOT NULL,first_seen timestamptz NOT NULL,last_seen timestamptz NOT NULL,
 FOREIGN KEY(agent_id,hour_start) REFERENCES client_connection_rollup_hours(agent_id,hour_start) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS client_connection_hour_lookup ON client_connection_hour_masks(agent_id,hour_start,engine,client_ip);
CREATE OR REPLACE FUNCTION track_client_connection_changes() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE keys_sql text;
BEGIN
 IF TG_TABLE_NAME='client_connection_locations' THEN
  IF TG_OP='UPDATE' THEN
   keys_sql := 'SELECT n.client_ip FROM changed_new n JOIN changed_old o USING(client_ip) WHERE (n.country_code,n.country,n.province) IS DISTINCT FROM (o.country_code,o.country,o.province)';
  ELSIF TG_OP='INSERT' THEN
   keys_sql := 'SELECT client_ip FROM changed_new WHERE country_code<>''''';
  ELSE
   keys_sql := 'SELECT client_ip FROM changed_old WHERE country_code<>''''';
  END IF;
  EXECUTE 'INSERT INTO client_connection_journal (xid,agent_id,engine,client_ip,day)
   SELECT pg_current_xact_id(),'''','''',client_ip,''-infinity''::date FROM ('||keys_sql||') keys ON CONFLICT DO NOTHING';
  RETURN NULL;
 END IF;
 IF TG_OP='UPDATE' THEN
  keys_sql := 'SELECT n.agent_id,n.engine,n.client_ip,n.bucket FROM changed_new n JOIN changed_old o USING(id) WHERE n.source=''core_logs'' AND n IS DISTINCT FROM o
   UNION ALL SELECT o.agent_id,o.engine,o.client_ip,o.bucket FROM changed_old o JOIN changed_new n USING(id)
   WHERE o.source=''core_logs'' AND n IS DISTINCT FROM o AND (n.agent_id,n.engine,n.client_ip,n.bucket,n.source) IS DISTINCT FROM (o.agent_id,o.engine,o.client_ip,o.bucket,o.source)';
 ELSIF TG_OP='INSERT' THEN
  keys_sql := 'SELECT agent_id,engine,client_ip,bucket FROM changed_new WHERE source=''core_logs''';
 ELSE
  keys_sql := 'SELECT agent_id,engine,client_ip,bucket FROM changed_old WHERE source=''core_logs''';
 END IF;
 -- The first change to a group in this transaction also invalidates its
 -- node/day. Publication and invalidation share the same row lock.
 -- A single journal entry can cover multiple hours (even across statements
 -- in the same transaction). Invalidate each changed hour from the keys.
 EXECUTE 'WITH changes AS MATERIALIZED (
   SELECT DISTINCT agent_id,engine,client_ip,date_trunc(''hour'',bucket,''UTC'') AS stamp FROM ('||keys_sql||') keys
  ), hours AS (
   INSERT INTO client_connection_rollup_hours AS h(agent_id,hour_start)
   SELECT DISTINCT agent_id,stamp FROM changes
   WHERE stamp>=date_trunc(''hour'',statement_timestamp(),''UTC'')-interval ''24 hours'' ORDER BY 1,2
   ON CONFLICT(agent_id,hour_start) DO UPDATE SET state=''pending'' WHERE h.state<>''pending''
  ), logged AS (
   INSERT INTO client_connection_journal(xid,agent_id,engine,client_ip,day)
   SELECT pg_current_xact_id(),agent_id,engine,client_ip,day FROM
   (SELECT DISTINCT agent_id,engine,client_ip,(stamp AT TIME ZONE ''UTC'')::date AS day FROM changes) grouped
   ON CONFLICT DO NOTHING RETURNING agent_id,day
  )
  INSERT INTO client_connection_rollup_days AS d(agent_id,day)
   SELECT DISTINCT agent_id,day::timestamp AT TIME ZONE ''UTC'' FROM logged ORDER BY 1,2
   ON CONFLICT(agent_id,day) DO UPDATE SET state=''pending'' WHERE d.state<>''pending''';
 RETURN NULL;
END $$;
DROP TRIGGER IF EXISTS client_connection_insert_changes ON client_connections;
CREATE TRIGGER client_connection_insert_changes AFTER INSERT ON client_connections REFERENCING NEW TABLE AS changed_new FOR EACH STATEMENT EXECUTE FUNCTION track_client_connection_changes();
DROP TRIGGER IF EXISTS client_connection_update_changes ON client_connections;
CREATE TRIGGER client_connection_update_changes AFTER UPDATE ON client_connections REFERENCING OLD TABLE AS changed_old NEW TABLE AS changed_new FOR EACH STATEMENT EXECUTE FUNCTION track_client_connection_changes();
DROP TRIGGER IF EXISTS client_connection_delete_changes ON client_connections;
CREATE TRIGGER client_connection_delete_changes AFTER DELETE ON client_connections REFERENCING OLD TABLE AS changed_old FOR EACH STATEMENT EXECUTE FUNCTION track_client_connection_changes();
DROP TRIGGER IF EXISTS client_location_insert_changes ON client_connection_locations;
CREATE TRIGGER client_location_insert_changes AFTER INSERT ON client_connection_locations REFERENCING NEW TABLE AS changed_new FOR EACH STATEMENT EXECUTE FUNCTION track_client_connection_changes();
DROP TRIGGER IF EXISTS client_location_update_changes ON client_connection_locations;
CREATE TRIGGER client_location_update_changes AFTER UPDATE ON client_connection_locations REFERENCING OLD TABLE AS changed_old NEW TABLE AS changed_new FOR EACH STATEMENT EXECUTE FUNCTION track_client_connection_changes();
DROP TRIGGER IF EXISTS client_location_delete_changes ON client_connection_locations;
CREATE TRIGGER client_location_delete_changes AFTER DELETE ON client_connection_locations REFERENCING OLD TABLE AS changed_old FOR EACH STATEMENT EXECUTE FUNCTION track_client_connection_changes();

-- Certificate resources use strict ownership even for panel administrators.
CREATE TABLE IF NOT EXISTS certificate_accounts (
 id text PRIMARY KEY, owner_id text NOT NULL, kind text NOT NULL CHECK(kind IN ('acme','dns')),
 metadata jsonb NOT NULL, secret text NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS certificate_accounts_owner ON certificate_accounts(owner_id,kind);
CREATE TABLE IF NOT EXISTS panel_certificates (
 id text PRIMARY KEY, owner_id text NOT NULL, metadata jsonb NOT NULL,
 version integer NOT NULL DEFAULT 0, auto_renew boolean NOT NULL DEFAULT false,
 next_attempt timestamptz NOT NULL DEFAULT now(), created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS panel_certificates_owner ON panel_certificates(owner_id);
CREATE TABLE IF NOT EXISTS managed_certificate_sources (
 id text PRIMARY KEY, agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
 owner_id text NOT NULL, config_id text NOT NULL, task_id text NOT NULL,
 engine text NOT NULL, share_id text NOT NULL DEFAULT '', domain text NOT NULL,
 certificate_id text REFERENCES panel_certificates(id) ON DELETE SET NULL,
 present boolean NOT NULL DEFAULT true, status text NOT NULL DEFAULT 'pending',
 error text NOT NULL DEFAULT '', last_synced timestamptz, last_requested timestamptz,
 UNIQUE(agent_id,owner_id,config_id,domain)
);
ALTER TABLE managed_certificate_sources ADD COLUMN IF NOT EXISTS source_kind text NOT NULL DEFAULT 'caddy';
ALTER TABLE managed_certificate_sources ADD COLUMN IF NOT EXISTS source_key text NOT NULL DEFAULT '';
DO $$ DECLARE constraint_name text; BEGIN
 FOR constraint_name IN SELECT conname FROM pg_constraint WHERE conrelid='managed_certificate_sources'::regclass AND contype='u' AND pg_get_constraintdef(oid)='UNIQUE (agent_id, owner_id, config_id, domain)'
 LOOP EXECUTE format('ALTER TABLE managed_certificate_sources DROP CONSTRAINT %I',constraint_name); END LOOP;
END $$;
CREATE UNIQUE INDEX IF NOT EXISTS managed_certificate_sources_identity ON managed_certificate_sources(agent_id,owner_id,config_id,domain,source_kind,source_key);
CREATE INDEX IF NOT EXISTS managed_certificate_sources_owner ON managed_certificate_sources(owner_id);
CREATE TABLE IF NOT EXISTS certificate_versions (
 certificate_id text NOT NULL REFERENCES panel_certificates(id) ON DELETE CASCADE,
 version integer NOT NULL, secret text NOT NULL, metadata jsonb NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(certificate_id,version)
);
CREATE TABLE IF NOT EXISTS certificate_grants (
 certificate_id text NOT NULL REFERENCES panel_certificates(id) ON DELETE CASCADE,
 user_id text NOT NULL REFERENCES panel_users(id) ON DELETE CASCADE,
 PRIMARY KEY(certificate_id,user_id)
);
CREATE TABLE IF NOT EXISTS certificate_orders (
 id text PRIMARY KEY, certificate_id text NOT NULL REFERENCES panel_certificates(id) ON DELETE CASCADE,
 owner_id text NOT NULL, status text NOT NULL, stage text NOT NULL DEFAULT 'queued',
 secret text NOT NULL, error text NOT NULL DEFAULT '', attempt integer NOT NULL DEFAULT 0,
 next_attempt timestamptz NOT NULL DEFAULT now(), created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS certificate_active_order ON certificate_orders(certificate_id)
 WHERE status IN ('queued','running','waiting_dns','validating','canceling');
CREATE INDEX IF NOT EXISTS certificate_orders_due ON certificate_orders(next_attempt) WHERE status IN ('queued','running','validating','canceling');
CREATE TABLE IF NOT EXISTS certificate_http_grants (
 agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
 user_id text NOT NULL REFERENCES panel_users(id) ON DELETE CASCADE, domain text NOT NULL,
 PRIMARY KEY(agent_id,domain)
);
CREATE TABLE IF NOT EXISTS certificate_http_challenges (
 order_id text NOT NULL REFERENCES certificate_orders(id) ON DELETE CASCADE,
 agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
 domain text NOT NULL, token text NOT NULL, value text NOT NULL, expires_at timestamptz NOT NULL,
 PRIMARY KEY(order_id,domain,token), UNIQUE(agent_id,domain,token)
);
CREATE TABLE IF NOT EXISTS certificate_bindings (
 certificate_id text NOT NULL REFERENCES panel_certificates(id),
 config_id text NOT NULL REFERENCES configs(id) ON DELETE CASCADE,
 owner_id text NOT NULL, version integer NOT NULL DEFAULT 0, config_version integer NOT NULL DEFAULT 0, enabled boolean NOT NULL DEFAULT false, task_id text NOT NULL DEFAULT '',
 status text NOT NULL DEFAULT 'pending', error text NOT NULL DEFAULT '', retry_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(certificate_id,config_id)
);
CREATE TABLE IF NOT EXISTS certificate_task_versions (
 task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
 certificate_id text NOT NULL REFERENCES panel_certificates(id), version integer NOT NULL,
 PRIMARY KEY(task_id,certificate_id)
);
CREATE TABLE IF NOT EXISTS certificate_dns_leases (
 name text NOT NULL, value text NOT NULL, order_id text NOT NULL REFERENCES certificate_orders(id) ON DELETE CASCADE,
 PRIMARY KEY(name,value)
);
-- Applied listener identity survives retirement independently of quota/history.
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS config_id text NOT NULL DEFAULT '';
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS config_version integer NOT NULL DEFAULT 0;
ALTER TABLE port_traffic_policies ADD COLUMN IF NOT EXISTS inbound_tag text NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS admin_api_keys (
 id text PRIMARY KEY,
 name varchar(100) NOT NULL,
 prefix varchar(24) NOT NULL,
 digest bytea NOT NULL UNIQUE CHECK(octet_length(digest)=32),
 creator_type text NOT NULL CHECK(creator_type IN ('user','environment')),
 creator_id text NOT NULL,
 owner_id text NOT NULL,
 permissions jsonb NOT NULL,
 ip_allowlist jsonb NOT NULL DEFAULT '[]'::jsonb,
 disabled boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz,
 last_used_at timestamptz,
 revoked_at timestamptz,
 revision bigint NOT NULL DEFAULT 1
);
ALTER TABLE admin_api_keys ADD COLUMN IF NOT EXISTS mode text NOT NULL DEFAULT 'read_only'
 CHECK(mode IN ('read_only','read_write'));
CREATE TABLE IF NOT EXISTS api_key_environment_creators (id text PRIMARY KEY);
CREATE TABLE IF NOT EXISTS api_key_work (
 kind text NOT NULL,
 work_id text NOT NULL,
 api_key_id text NOT NULL REFERENCES admin_api_keys(id) ON DELETE CASCADE,
 permissions jsonb NOT NULL,
 PRIMARY KEY(kind,work_id)
);
CREATE INDEX IF NOT EXISTS api_key_work_target_idx ON api_key_work(work_id,kind);
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS api_key_id text NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS api_key_permissions jsonb NOT NULL DEFAULT '[]'::jsonb;

CREATE INDEX IF NOT EXISTS admin_api_keys_creator_idx ON admin_api_keys(creator_type,creator_id,created_at DESC);

CREATE OR REPLACE FUNCTION revoke_admin_api_keys_for_user() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='DELETE' THEN
  UPDATE admin_api_keys SET revoked_at=now(),revision=revision+1
   WHERE creator_type='user' AND creator_id=OLD.id AND revoked_at IS NULL;
  RETURN OLD;
 END IF;
 IF NEW.disabled OR NEW.role<>OLD.role OR NEW.auth_revision<>OLD.auth_revision THEN
  UPDATE admin_api_keys SET revoked_at=now(),revision=revision+1
   WHERE creator_type='user' AND creator_id=NEW.id AND revoked_at IS NULL;
 END IF;
 RETURN NEW;
END;
$$;
DROP TRIGGER IF EXISTS panel_users_revoke_api_keys ON panel_users;
CREATE TRIGGER panel_users_revoke_api_keys BEFORE UPDATE OR DELETE ON panel_users
 FOR EACH ROW EXECUTE FUNCTION revoke_admin_api_keys_for_user();
UPDATE account_themes SET theme_id='analytics' WHERE theme_id='classic';
ALTER TABLE account_themes DROP CONSTRAINT IF EXISTS account_themes_theme_id_check;
ALTER TABLE account_themes ADD CONSTRAINT account_themes_theme_id_check CHECK (theme_id='analytics');
ALTER TABLE panel_settings DROP COLUMN IF EXISTS komari_url;
ALTER TABLE panel_settings DROP COLUMN IF EXISTS komari_api_key;
UPDATE agents SET labels=labels - 'komari_uuid' WHERE labels ? 'komari_uuid';

-- NULL marks legacy reads for which an explicit source can no longer be proven.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS existing_source_id text;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS notification_failure_attempt integer NOT NULL DEFAULT -1;
CREATE INDEX IF NOT EXISTS notification_failed_tasks ON tasks(finished_at,id) WHERE status='failed' AND notification_failure_attempt<attempt;
-- Notification source journal, per-user rule state and a durable bounded outbox.
CREATE TABLE IF NOT EXISTS notification_configs (
 owner_id text PRIMARY KEY, content text NOT NULL DEFAULT '', revision bigint NOT NULL DEFAULT 1,
 cursor bigint NOT NULL DEFAULT 0, created_at timestamptz NOT NULL DEFAULT now(), scanned_at timestamptz NOT NULL DEFAULT 'epoch'
);
CREATE TABLE IF NOT EXISTS notification_events (
 id bigserial PRIMARY KEY, source_key text UNIQUE NOT NULL, owner_id text NOT NULL,
 event jsonb NOT NULL, resource_owner text NOT NULL DEFAULT '', created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS notification_events_created ON notification_events(created_at);
CREATE TABLE IF NOT EXISTS notification_rule_states (
 owner_id text NOT NULL REFERENCES notification_configs(owner_id) ON DELETE CASCADE,
 rule_id text NOT NULL, resource text NOT NULL, state jsonb NOT NULL,
 PRIMARY KEY(owner_id,rule_id,resource)
);
CREATE TABLE IF NOT EXISTS notification_deliveries (
 id bigserial PRIMARY KEY, owner_id text NOT NULL, rule_id text NOT NULL, channel_id text NOT NULL,
 principal_stamp text NOT NULL DEFAULT '', dedupe text NOT NULL, event jsonb NOT NULL, resource_owner text NOT NULL DEFAULT '',
 status text NOT NULL DEFAULT 'pending', attempts integer NOT NULL DEFAULT 0,
 next_at timestamptz NOT NULL DEFAULT now(), lease_until timestamptz, lease_id text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(),
 error text NOT NULL DEFAULT '', UNIQUE(owner_id,rule_id,channel_id,dedupe)
);
ALTER TABLE notification_deliveries ADD COLUMN IF NOT EXISTS preparation_failures integer NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX IF NOT EXISTS notification_source_delivery ON notification_deliveries(owner_id,channel_id,dedupe) WHERE dedupe LIKE 'source:%';
CREATE INDEX IF NOT EXISTS notification_deliveries_due ON notification_deliveries(next_at,id) WHERE status IN ('pending','sending');
CREATE INDEX IF NOT EXISTS notification_deliveries_owner ON notification_deliveries(owner_id,id DESC);
CREATE TABLE IF NOT EXISTS notification_update_cache (
 id integer PRIMARY KEY CHECK(id=1), version text NOT NULL DEFAULT '', error text NOT NULL DEFAULT '',
 published_at timestamptz, checked_at timestamptz NOT NULL DEFAULT 'epoch', next_at timestamptz NOT NULL DEFAULT 'epoch', lease_until timestamptz
);
INSERT INTO notification_update_cache(id) VALUES(1) ON CONFLICT DO NOTHING;
INSERT INTO notification_configs(owner_id) SELECT id FROM panel_users ON CONFLICT DO NOTHING;
INSERT INTO notification_configs(owner_id) SELECT owner_id FROM user_panel_settings ON CONFLICT DO NOTHING;
INSERT INTO notification_configs(owner_id) VALUES('') ON CONFLICT DO NOTHING;
ALTER TABLE tasks ALTER COLUMN agent_id DROP NOT NULL;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS failure_key text;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS failure_count integer NOT NULL DEFAULT 1;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS last_failure_at timestamptz;
CREATE INDEX IF NOT EXISTS tasks_failure_key_idx ON tasks(owner_id,failure_key,created_at DESC) WHERE failure_key IS NOT NULL;
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_panel_failure_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_panel_failure_check CHECK (
 (action='panel-failure' AND status='failed' AND attempt=0 AND started_at IS NULL AND lease_id IS NULL)
 OR (action='network-diagnostic' AND agent_id IS NULL AND attempt=1 AND lease_id IS NULL)
 OR (action NOT IN ('panel-failure','network-diagnostic') AND agent_id IS NOT NULL)
);
CREATE TABLE IF NOT EXISTS task_diagnostics (
 task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
 attempt integer NOT NULL,
 output text NOT NULL,
 error text NOT NULL,
 source text NOT NULL DEFAULT 'legacy-agent',
 PRIMARY KEY(task_id,attempt)
);
ALTER TABLE task_diagnostics ADD COLUMN IF NOT EXISTS executed_attempt integer;
CREATE TABLE IF NOT EXISTS task_diagnostic_uploads (
 task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
 lease_id text NOT NULL,
 chunk_index integer NOT NULL,
 chunk_count integer NOT NULL,
 digest text NOT NULL,
 content text NOT NULL,
 PRIMARY KEY(task_id,lease_id,chunk_index)
);

CREATE TABLE IF NOT EXISTS task_imports (
 task_id text PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
 snapshot_task_id text REFERENCES tasks(id) ON DELETE SET NULL,
 expected_config_id text NOT NULL DEFAULT '', expected_version integer NOT NULL,
 name varchar(100) NOT NULL, description varchar(300) NOT NULL DEFAULT '',
 snapshot text NOT NULL, target_config_id text NOT NULL, retry_of text REFERENCES tasks(id) ON DELETE SET NULL
);

-- An unchanged binding can reuse a task and still acknowledge its own request.
CREATE TABLE IF NOT EXISTS config_binding_receipts (
 submission_id text PRIMARY KEY,
 task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
 owner_id text NOT NULL,
 api_key_id text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS config_binding_receipts_task_idx ON config_binding_receipts(task_id);
CREATE INDEX IF NOT EXISTS config_binding_receipts_owner_idx ON config_binding_receipts(owner_id);


-- A retained identity must not become executable again when task history
-- expires or an issued certificate is removed. Do not copy logs or secrets.
CREATE TABLE IF NOT EXISTS task_batch_receipts (
 owner_id text NOT NULL, api_key_id text NOT NULL, batch_id text NOT NULL,
 agent_id text NOT NULL, instance_id text NOT NULL, action text NOT NULL, engine text NOT NULL,
 config_id text NOT NULL, config_version integer NOT NULL, payload_hash bytea NOT NULL,
 task_id text NOT NULL DEFAULT '', task_created_at timestamptz, created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(owner_id,api_key_id,batch_id,agent_id)
);
CREATE INDEX IF NOT EXISTS task_batch_receipts_latest_node_idx
 ON task_batch_receipts(owner_id,api_key_id,created_at DESC,batch_id DESC)
 WHERE action IN ('upgrade-agent','install','start','stop','restart');
CREATE TABLE IF NOT EXISTS certificate_operation_receipts (
 owner_id text NOT NULL, api_key_id text NOT NULL, operation_id text NOT NULL,
 payload_hash bytea NOT NULL, certificate_id text NOT NULL DEFAULT '', order_id text NOT NULL DEFAULT '',
 PRIMARY KEY(owner_id,api_key_id,operation_id)
);

-- A chain owns ordinary immutable deploy tasks. Only the last hop starts
-- unblocked. Advance in the receipt transaction, including cancellation and
-- dispatch failures, even if the submitting browser is no longer connected.
CREATE TABLE IF NOT EXISTS port_forward_steps (
 operation_id text NOT NULL,
 position integer NOT NULL,
 step_count integer NOT NULL,
 tag text NOT NULL,
 port integer NOT NULL,
 task_id text NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
 request_hash text NOT NULL,
 blocked boolean NOT NULL,
 PRIMARY KEY (operation_id, position)
);
CREATE OR REPLACE FUNCTION advance_port_forward_chain() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE step port_forward_steps%ROWTYPE;
BEGIN
 SELECT * INTO step FROM port_forward_steps WHERE task_id=NEW.id;
 IF NOT FOUND THEN RETURN NULL; END IF;
 IF NEW.status='succeeded' THEN
  UPDATE port_forward_steps SET blocked=false
   WHERE operation_id=step.operation_id AND position=step.position-1;
 ELSE
  UPDATE tasks t SET status='canceled',finished_at=now(),config_content=NULL,error='downstream deployment did not succeed'
   FROM port_forward_steps s WHERE s.operation_id=step.operation_id AND s.position<step.position
   AND t.id=s.task_id AND t.status='pending';
 END IF;
 RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER port_forward_receipt AFTER UPDATE OF status ON tasks
 FOR EACH ROW WHEN (NEW.action='deploy' AND OLD.status IN ('pending','running')
 AND NEW.status IN ('succeeded','failed','canceled') AND pg_trigger_depth()=0)
 EXECUTE FUNCTION advance_port_forward_chain();

-- Diagnostic sessions have independent, renewable execution leases so an
-- iperf listener never holds the ordinary single-task dispatch slot.
CREATE TABLE IF NOT EXISTS network_diagnostic_capabilities (
 agent_id text PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
 capabilities jsonb NOT NULL CHECK(octet_length(capabilities::text)<=16384),
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS network_diagnostic_grants (
 share_id text PRIMARY KEY REFERENCES agent_shares(id) ON DELETE CASCADE,
 enabled boolean NOT NULL DEFAULT false,
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS network_diagnostic_sessions (
 id text PRIMARY KEY,
 owner_id text NOT NULL,
 api_key_id text NOT NULL DEFAULT '',
 owner_admin boolean NOT NULL,
 request_id text NOT NULL,
 node1 text NOT NULL,
 node2 text NOT NULL CHECK(node1<>node2),
 node_ids text[] NOT NULL DEFAULT '{}'::text[],
 document jsonb NOT NULL CHECK(octet_length(document::text)<=2097152),
 state text NOT NULL CHECK(state IN ('preparing','running','stopping','succeeded','failed','canceled','cleanup_pending')),
 deadline timestamptz NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(owner_id,request_id)
);
ALTER TABLE network_diagnostic_sessions ADD COLUMN IF NOT EXISTS node_ids text[] NOT NULL DEFAULT '{}'::text[];
ALTER TABLE network_diagnostic_sessions DROP CONSTRAINT IF EXISTS network_diagnostic_sessions_id_fkey;
-- Only pre-v120 probes and authorization-only receipts expire with tasks.
ALTER TABLE network_diagnostic_sessions ADD COLUMN IF NOT EXISTS dependent_task_id text REFERENCES tasks(id) ON DELETE CASCADE;
-- A retired account no longer owns an idempotency key. Keep the original
-- request in its report, not in the administrator's replay namespace.
ALTER TABLE network_diagnostic_sessions ALTER COLUMN request_id DROP NOT NULL;
-- Derive once on write (including legacy rows), not for every result on
-- every page of the date rail. A missing legacy sample is not a zero.
ALTER TABLE network_diagnostic_sessions ADD COLUMN IF NOT EXISTS measurement_status text GENERATED ALWAYS AS (
 CASE WHEN state='succeeded' AND jsonb_path_exists(document,
   '$.results.*.output ? (@.reached == false || @.reached == "false" || @.received == 0 ||
    @.path_end.reason == "unreachable" || @.path_end.reason == "max_hops" ||
    @.StopReason.reason == "unreachable" || @.StopReason.reason == "max_hops")')
 THEN 'unreached' ELSE state END
) STORED;
CREATE INDEX IF NOT EXISTS network_diagnostic_dependent_idx ON network_diagnostic_sessions(dependent_task_id) WHERE dependent_task_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS network_diagnostic_probe_expiry_idx ON network_diagnostic_sessions(created_at,id)
 WHERE dependent_task_id IS NULL AND state IN ('succeeded','failed','canceled') AND ` + diagnosticIsTopologyProbe + `;
CREATE INDEX IF NOT EXISTS network_diagnostic_archive_idx ON network_diagnostic_sessions(owner_id,created_at DESC,id DESC)
 WHERE state IN ('succeeded','failed','canceled');
-- Keep the tools picker and archive off the much larger topology history.
-- Authorization-only receipts have no document ID and are not reports.
CREATE INDEX IF NOT EXISTS network_diagnostic_manual_idx ON network_diagnostic_sessions
 (owner_id,(document#>>'{request,parameters,tool}'),created_at DESC,id DESC)
 WHERE state IN ('succeeded','failed','canceled') AND document ? 'id' AND NOT ` + diagnosticIsTopologyProbe + `;
CREATE INDEX IF NOT EXISTS network_diagnostic_active_idx ON network_diagnostic_sessions(deadline)
 WHERE state IN ('preparing','running','stopping','cleanup_pending');

CREATE TABLE IF NOT EXISTS shared_process_usage (
 share_id text NOT NULL REFERENCES agent_shares(id) ON DELETE CASCADE,
 engine text NOT NULL,
 epoch text NOT NULL,
 used_bytes bigint NOT NULL CHECK (used_bytes>=0),
 sampled_at timestamptz NOT NULL,
 PRIMARY KEY (share_id,engine,epoch)
);

-- Historical observations alone do not distinguish a manual stop from a
-- node restart. Only adopt an unambiguous, retained lifecycle task.
ALTER TABLE agent_shared_instance_ownership ADD COLUMN IF NOT EXISTS desired_running boolean;
UPDATE agent_shared_instance_ownership o SET desired_running=EXISTS(
 SELECT 1 FROM tasks t WHERE t.id=o.last_task_id AND t.agent_id=o.agent_id AND t.engine=o.engine
 AND t.shared_instance AND t.shared_traffic_id=o.share_id AND t.config_id=o.config_id AND t.config_version=o.config_version
 AND t.status='succeeded' AND (t.action IN ('start','restart') OR t.action='deploy' AND t.id=o.applied_task_id
 AND (o.running OR EXISTS(SELECT 1 FROM port_traffic_policies p WHERE p.agent_id=o.agent_id AND p.engine=o.engine
 AND p.share_id=o.share_id AND p.config_id=o.config_id AND p.config_version=o.config_version AND p.monitoring_enabled))))
 WHERE desired_running IS NULL;
ALTER TABLE agent_shared_instance_ownership ALTER COLUMN desired_running SET DEFAULT false;
ALTER TABLE agent_shared_instance_ownership ALTER COLUMN desired_running SET NOT NULL;
ALTER TABLE agent_shared_instance_ownership ADD COLUMN IF NOT EXISTS next_auto_start timestamptz;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS shared_auto_start boolean NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS dashboard_probe_pairs (
 id text PRIMARY KEY,
 owner_id text NOT NULL,
 name varchar(80) NOT NULL DEFAULT '',
 group_name varchar(40) NOT NULL DEFAULT '',
 group_name_auto boolean NOT NULL DEFAULT false,
 target_mode varchar(16) NOT NULL DEFAULT '' CHECK (target_mode IN ('','ip')),
 node1_agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
 node1_instance_id text NOT NULL DEFAULT '',
 node1_address text NOT NULL,
 node2_agent_id text NOT NULL DEFAULT '',
 node2_instance_id text NOT NULL DEFAULT '',
 node2_address text NOT NULL,
 nodes jsonb NOT NULL DEFAULT '[]'::jsonb,
 bidirectional boolean NOT NULL DEFAULT false,
 parameters jsonb NOT NULL,
 auto_enabled boolean NOT NULL DEFAULT false,
 auto_interval_seconds integer NOT NULL DEFAULT 60 CHECK (auto_interval_seconds BETWEEN 15 AND 3600),
 last_session_id text NOT NULL DEFAULT '',
 last_run_at timestamptz,
 next_run_at timestamptz,
 revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE dashboard_probe_pairs ADD COLUMN IF NOT EXISTS group_name varchar(40) NOT NULL DEFAULT '';
ALTER TABLE dashboard_probe_pairs ADD COLUMN IF NOT EXISTS group_name_auto boolean NOT NULL DEFAULT false;
ALTER TABLE dashboard_probe_pairs ADD COLUMN IF NOT EXISTS nodes jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE dashboard_probe_pairs ADD COLUMN IF NOT EXISTS capture_route_on_anomaly boolean NOT NULL DEFAULT false;
ALTER TABLE dashboard_probe_pairs DROP CONSTRAINT IF EXISTS dashboard_probe_pairs_group_nonempty_check;
ALTER TABLE dashboard_probe_pairs ADD CONSTRAINT dashboard_probe_pairs_group_nonempty_check CHECK (btrim(group_name) <> '' AND group_name = btrim(group_name));
CREATE UNIQUE INDEX IF NOT EXISTS dashboard_probe_pairs_owner_group_uidx ON dashboard_probe_pairs(owner_id, group_name);
CREATE INDEX IF NOT EXISTS dashboard_probe_pairs_owner_idx ON dashboard_probe_pairs(owner_id, created_at ASC, id ASC);
CREATE INDEX IF NOT EXISTS dashboard_probe_pairs_due_idx ON dashboard_probe_pairs(next_run_at) WHERE auto_enabled;
CREATE INDEX IF NOT EXISTS dashboard_probe_pairs_session_idx ON dashboard_probe_pairs(last_session_id) WHERE last_session_id <> '';
CREATE TABLE IF NOT EXISTS dashboard_probe_samples (
 id text PRIMARY KEY,
 pair_id text NOT NULL REFERENCES dashboard_probe_pairs(id) ON DELETE CASCADE,
 session_id text NOT NULL,
 state text NOT NULL CHECK (state IN ('succeeded','failed','canceled')),
 forward jsonb,
 reverse jsonb,
 hops jsonb NOT NULL DEFAULT '[]'::jsonb,
 error text NOT NULL DEFAULT '',
 sampled_at timestamptz NOT NULL,
 UNIQUE(pair_id, session_id)
);
ALTER TABLE dashboard_probe_samples ADD COLUMN IF NOT EXISTS hops jsonb NOT NULL DEFAULT '[]'::jsonb;
CREATE INDEX IF NOT EXISTS dashboard_probe_samples_pair_idx ON dashboard_probe_samples(pair_id, sampled_at DESC, id DESC);

-- A separate, HOT-updatable row avoids locking the scheduler's pair on every
-- result. Transition tables count only actual changes (including ON CONFLICT
-- and cascades), once per affected pair rather than once per expired sample.
CREATE TABLE IF NOT EXISTS dashboard_probe_sample_counts (
 pair_id text PRIMARY KEY REFERENCES dashboard_probe_pairs(id) ON DELETE CASCADE,
 retained bigint NOT NULL CHECK (retained >= 0)
) WITH (fillfactor = 70);

-- One pending marker per changed five-minute span, including late reports.
-- A NULL tally is always read through from the source, never treated as zero.
CREATE TABLE IF NOT EXISTS dashboard_probe_rollups (
 pair_id text NOT NULL REFERENCES dashboard_probe_pairs(id) ON DELETE CASCADE,
 bucket timestamptz NOT NULL,
 bidirectional boolean,
 tallies jsonb,
 PRIMARY KEY (pair_id, bucket)
);
CREATE INDEX IF NOT EXISTS dashboard_probe_rollups_pending_idx ON dashboard_probe_rollups(bucket, pair_id) WHERE tallies IS NULL;

CREATE OR REPLACE FUNCTION track_dashboard_probe_samples() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP = 'TRUNCATE' THEN
   DELETE FROM dashboard_probe_sample_counts;
   DELETE FROM dashboard_probe_rollups;
   RETURN NULL;
 END IF;
 IF TG_OP <> 'INSERT' THEN
   WITH deltas AS (SELECT pair_id,count(*) n FROM old_samples GROUP BY pair_id),
   locked AS MATERIALIZED (
     SELECT c.pair_id,d.n FROM dashboard_probe_sample_counts c JOIN deltas d USING(pair_id)
     ORDER BY c.pair_id FOR NO KEY UPDATE OF c
   )
   UPDATE dashboard_probe_sample_counts c SET retained=c.retained-l.n FROM locked l WHERE c.pair_id=l.pair_id;
   -- Also lock pending markers: a concurrent builder may be publishing an
   -- older snapshot. Avoid rewriting a marker that is already dirty.
   WITH changed AS (SELECT DISTINCT pair_id,date_bin('5 minutes',sampled_at,'epoch') bucket FROM old_samples),
   locked AS MATERIALIZED (
     SELECT r.pair_id,r.bucket,r.tallies IS NOT NULL ready FROM dashboard_probe_rollups r JOIN changed USING(pair_id,bucket)
     ORDER BY r.pair_id,r.bucket FOR NO KEY UPDATE OF r
   )
   UPDATE dashboard_probe_rollups r SET tallies=NULL FROM locked l
   WHERE l.ready AND r.pair_id=l.pair_id AND r.bucket=l.bucket;
 END IF;
 IF TG_OP <> 'DELETE' THEN
   INSERT INTO dashboard_probe_sample_counts(pair_id,retained)
   SELECT pair_id,count(*) FROM new_samples GROUP BY pair_id ORDER BY pair_id
   ON CONFLICT (pair_id) DO UPDATE SET retained=dashboard_probe_sample_counts.retained+excluded.retained;
   INSERT INTO dashboard_probe_rollups AS r(pair_id,bucket)
   SELECT DISTINCT pair_id,date_bin('5 minutes',sampled_at,'epoch') FROM new_samples ORDER BY 1,2
   ON CONFLICT (pair_id,bucket) DO UPDATE SET tallies=NULL WHERE r.tallies IS NOT NULL;
 END IF;
 RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER dashboard_probe_count_insert AFTER INSERT ON dashboard_probe_samples
 REFERENCING NEW TABLE AS new_samples FOR EACH STATEMENT EXECUTE FUNCTION track_dashboard_probe_samples();
CREATE OR REPLACE TRIGGER dashboard_probe_count_delete AFTER DELETE ON dashboard_probe_samples
 REFERENCING OLD TABLE AS old_samples FOR EACH STATEMENT EXECUTE FUNCTION track_dashboard_probe_samples();
CREATE OR REPLACE TRIGGER dashboard_probe_count_update AFTER UPDATE ON dashboard_probe_samples
 REFERENCING OLD TABLE AS old_samples NEW TABLE AS new_samples FOR EACH STATEMENT EXECUTE FUNCTION track_dashboard_probe_samples();
CREATE OR REPLACE TRIGGER dashboard_probe_count_truncate AFTER TRUNCATE ON dashboard_probe_samples
 FOR EACH STATEMENT EXECUTE FUNCTION track_dashboard_probe_samples();

CREATE TABLE IF NOT EXISTS dashboard_probe_route_snapshots (
 id text PRIMARY KEY,
 pair_id text NOT NULL REFERENCES dashboard_probe_pairs(id) ON DELETE CASCADE,
 owner_id text NOT NULL,
 hop_index integer NOT NULL CHECK (hop_index >= 0),
 direction varchar(16) NOT NULL CHECK (direction IN ('forward','reverse')),
 mode varchar(16) NOT NULL CHECK (mode IN ('mtr','traceroute')),
 protocol varchar(8) NOT NULL CHECK (protocol IN ('icmp','tcp')),
 port integer NOT NULL DEFAULT 0 CHECK (port BETWEEN 0 AND 65535),
 trigger_kind varchar(16) NOT NULL CHECK (trigger_kind IN ('manual','anomaly')),
 session_id text NOT NULL DEFAULT '',
 path_fingerprint text NOT NULL DEFAULT '',
 backbone varchar(32) NOT NULL DEFAULT '',
 hop_count integer NOT NULL DEFAULT 0,
 reached boolean NOT NULL DEFAULT false,
 stop_reason text NOT NULL DEFAULT '',
 target_avg_ms double precision,
 target_loss_percent double precision NOT NULL DEFAULT 0,
 changed_from_previous boolean NOT NULL DEFAULT false,
 previous_backbone varchar(32) NOT NULL DEFAULT '',
 previous_hop_count integer NOT NULL DEFAULT 0,
 previous_avg_ms double precision,
 document jsonb NOT NULL DEFAULT '{}'::jsonb,
 captured_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS dashboard_probe_route_snapshots_lookup_idx
 ON dashboard_probe_route_snapshots(pair_id, hop_index, direction, captured_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS dashboard_probe_route_snapshots_owner_idx
 ON dashboard_probe_route_snapshots(owner_id, captured_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS dashboard_probe_route_snapshots_session_uidx
 ON dashboard_probe_route_snapshots(pair_id, session_id, hop_index, direction) WHERE session_id <> '';

-- A task can expire before its history or vice versa. Mirror attempt metadata
-- in the same transaction, including failures without a provider report.
CREATE TABLE IF NOT EXISTS ip_quality_history (
    id text PRIMARY KEY, owner_id text NOT NULL, agent_id text NOT NULL,
    status text NOT NULL, error text, created_at timestamptz NOT NULL,
    started_at timestamptz, finished_at timestamptz
);
CREATE INDEX IF NOT EXISTS ip_quality_history_owner_idx ON ip_quality_history(owner_id,created_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS ip_quality_history_latest_idx ON ip_quality_history(agent_id,created_at DESC,id DESC) INCLUDE(status);
CREATE INDEX IF NOT EXISTS ip_quality_history_owned_latest_idx ON ip_quality_history(agent_id,owner_id,created_at DESC,id DESC) INCLUDE(status);
CREATE INDEX IF NOT EXISTS ip_quality_history_success_idx ON ip_quality_history(agent_id,created_at DESC,id DESC) WHERE status='succeeded';
CREATE INDEX IF NOT EXISTS ip_quality_history_retention_idx ON ip_quality_history(owner_id,(COALESCE(finished_at,created_at)),id) WHERE status IN ('succeeded','failed','canceled');
DO $quality_backfill$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='ip_quality_reports'::regclass AND confrelid='tasks'::regclass) THEN
        INSERT INTO ip_quality_history(id,owner_id,agent_id,status,error,created_at,started_at,finished_at)
        SELECT id,owner_id,agent_id,status,error,created_at,started_at,finished_at FROM tasks WHERE action='ip-quality'
        ON CONFLICT DO NOTHING;
    END IF;
END
$quality_backfill$;
ALTER TABLE ip_quality_reports DROP CONSTRAINT IF EXISTS ip_quality_reports_task_id_fkey;
ALTER TABLE ip_quality_reports ADD CONSTRAINT ip_quality_reports_task_id_fkey FOREIGN KEY(task_id) REFERENCES ip_quality_history(id) ON DELETE CASCADE;
ALTER TABLE ip_quality_archives DROP CONSTRAINT IF EXISTS ip_quality_archives_task_id_fkey;
ALTER TABLE ip_quality_archives ADD CONSTRAINT ip_quality_archives_task_id_fkey FOREIGN KEY(task_id) REFERENCES ip_quality_history(id) ON DELETE CASCADE;
-- Only small per-workspace generation values participate in conditional
-- reads. Report bytes and the date rail stay cold until a mutation commits.
CREATE TABLE IF NOT EXISTS ip_quality_versions (
    agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    owner_id text NOT NULL, generation uuid NOT NULL, PRIMARY KEY(agent_id,owner_id)
);
CREATE OR REPLACE FUNCTION track_ip_quality_version() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE workspaces text;
BEGIN
    IF TG_TABLE_NAME='ip_quality_history' THEN
        workspaces := 'SELECT agent_id,owner_id FROM changed';
    ELSE
        workspaces := 'SELECT t.agent_id,t.owner_id FROM changed c JOIN ip_quality_history t ON t.id=c.task_id';
    END IF;
    IF TG_OP='UPDATE' THEN
        workspaces := workspaces || ' UNION ALL ' || replace(workspaces,'FROM changed','FROM prior');
    END IF;
    EXECUTE 'INSERT INTO ip_quality_versions(agent_id,owner_id,generation)
        SELECT w.agent_id,w.owner_id,gen_random_uuid() FROM ('||workspaces||') w
        JOIN agents a ON a.id=w.agent_id GROUP BY 1,2 ORDER BY 1,2
        ON CONFLICT(agent_id,owner_id) DO UPDATE SET generation=excluded.generation';
    RETURN NULL;
END $$;
DO $quality_versions$
DECLARE relation_name text;
BEGIN
    FOREACH relation_name IN ARRAY ARRAY['ip_quality_history','ip_quality_reports','ip_quality_archives'] LOOP
        EXECUTE format('CREATE OR REPLACE TRIGGER quality_insert AFTER INSERT ON %I REFERENCING NEW TABLE AS changed
            FOR EACH STATEMENT EXECUTE FUNCTION track_ip_quality_version()',relation_name);
        EXECUTE format('CREATE OR REPLACE TRIGGER quality_update AFTER UPDATE ON %I REFERENCING NEW TABLE AS changed OLD TABLE AS prior
            FOR EACH STATEMENT EXECUTE FUNCTION track_ip_quality_version()',relation_name);
        EXECUTE format('CREATE OR REPLACE TRIGGER quality_delete AFTER DELETE ON %I REFERENCING OLD TABLE AS changed
            FOR EACH STATEMENT EXECUTE FUNCTION track_ip_quality_version()',relation_name);
    END LOOP;
END
$quality_versions$;
CREATE OR REPLACE FUNCTION sync_ip_quality_history() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='INSERT' THEN
        INSERT INTO ip_quality_history(id,owner_id,agent_id,status,error,created_at,started_at,finished_at)
        VALUES(NEW.id,NEW.owner_id,NEW.agent_id,NEW.status,NEW.error,NEW.created_at,NEW.started_at,NEW.finished_at);
    ELSE
        -- Never resurrect an independently expired record.
        UPDATE ip_quality_history SET owner_id=NEW.owner_id,agent_id=NEW.agent_id,status=NEW.status,error=NEW.error,
            created_at=NEW.created_at,started_at=NEW.started_at,finished_at=NEW.finished_at WHERE id=NEW.id;
    END IF;
    RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER ip_quality_history_sync AFTER INSERT OR UPDATE ON tasks
    FOR EACH ROW WHEN (NEW.action='ip-quality') EXECUTE FUNCTION sync_ip_quality_history();
`
