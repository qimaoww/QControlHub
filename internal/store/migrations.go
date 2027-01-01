package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func (s *Store) migrate(ctx context.Context) error {
	connection, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer connection.Release()
	slog.Info("waiting for PostgreSQL migration lock", "backend_pid", connection.Conn().PgConn().PID())
	if _, err := connection.Exec(ctx, "SELECT pg_advisory_lock($1)", int64(0x52464f524745)); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := connection.Exec(cleanup, "SELECT pg_advisory_unlock($1)", int64(0x52464f524745)); err != nil {
			slog.Warn("release PostgreSQL migration lock", "error", err)
		}
	}()
	if _, err := connection.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS qcontrolhub_schema_migrations (
			version integer PRIMARY KEY CHECK (version > 0),
			applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("initialize schema migration ledger: %w", err)
	}
	var appliedVersion int
	if err := connection.QueryRow(ctx, `SELECT COALESCE(max(version),0) FROM qcontrolhub_schema_migrations`).Scan(&appliedVersion); err != nil {
		return fmt.Errorf("read schema migration version: %w", err)
	}
	if appliedVersion > currentSchemaVersion {
		return fmt.Errorf("database schema version %d is newer than this QControlHub binary supports (%d)", appliedVersion, currentSchemaVersion)
	}
	if appliedVersion == currentSchemaVersion {
		return nil
	}
	started := time.Now()
	slog.Info("applying PostgreSQL schema migration", "from_version", appliedVersion, "to_version", currentSchemaVersion,
		"hint", "retained log indexes may take several minutes; readiness waits until migration commits")

	tx, err := connection.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback(ctx)
	if appliedVersion < 103 {
		// Only discard derived tracking state. The new journal starts with
		// the first read snapshot; no observation or geography is rewritten.
		if _, err := tx.Exec(ctx, `DROP TABLE IF EXISTS client_connection_changes,client_connection_revision`); err != nil {
			return fmt.Errorf("replace client connection change counter: %w", err)
		}
	}

	if appliedVersion < 74 {
		// PostgreSQL names the old inline engine CHECK tasks_check because it
		// references both action and engine. Replacing tasks_engine_check never
		// removed that second rule. Only this confirmed historical name is
		// superseded; keep every other integrity constraint. schemaSQL now names
		// the inline rule explicitly so fresh installs cannot recreate it.
		if _, err := tx.Exec(ctx, `ALTER TABLE IF EXISTS tasks DROP CONSTRAINT IF EXISTS tasks_check`); err != nil {
			return fmt.Errorf("schema v74 remove superseded tasks_check: %w", err)
		}
	}
	// substore_sync_targets was split out of the legacy single-target settings
	// row in schema v31. Create and populate that table before the rest of the
	// schema so the legacy substore_sync_items rows can receive their target_id.
	// Keep this compatibility work tied to the v31 boundary; running it from
	// schemaSQL would recreate the default group after a later migration finds
	// the local target table empty.
	if appliedVersion < 31 {
		if _, err := tx.Exec(ctx, `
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
			)`); err != nil {
			return fmt.Errorf("prepare legacy Sub-Store sync target: %w", err)
		}
		var legacySettingsTable bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('substore_sync_settings') IS NOT NULL`).Scan(&legacySettingsTable); err != nil {
			return fmt.Errorf("inspect legacy Sub-Store settings: %w", err)
		}
		if legacySettingsTable {
			if _, err := tx.Exec(ctx, `
			INSERT INTO substore_sync_targets (
				id,display_name,subscription_name,integration_id,last_synced_at,last_sync_status,last_sync_error,created_at,updated_at
			)
			SELECT
				'sst_default',subscription_name,subscription_name,integration_id,last_synced_at,last_sync_status,last_sync_error,updated_at,updated_at
			FROM substore_sync_settings
			WHERE NOT EXISTS (SELECT 1 FROM substore_sync_targets)
			ON CONFLICT DO NOTHING`); err != nil {
				return fmt.Errorf("migrate legacy Sub-Store sync target: %w", err)
			}
		}
	}
	if appliedVersion < 51 {
		// The unique constraint on (agent_id, port) already serves every lookup
		// this index could: it has the same leading columns, so the planner can
		// use it for any predicate on agent_id alone. A live instance showed the
		// duplicate carrying zero scans while it was maintained on every policy
		// write. schemaSQL no longer creates it either, so this only has to
		// remove the copies that already exist.
		if _, err := tx.Exec(ctx, `DROP INDEX IF EXISTS port_traffic_policies_agent_idx`); err != nil {
			return fmt.Errorf("drop duplicate traffic policy index: %w", err)
		}
	}
	if appliedVersion < 50 {
		// Agent metrics move into a narrow side table and the agents row is
		// squeezed, so that the once-per-second push and the once-per-heartbeat
		// liveness stamp both update on-page instead of rewriting a wide row and
		// every index that points at it.
		if err := splitAgentLiveState(ctx, tx); err != nil {
			return fmt.Errorf("split agent live state: %w", err)
		}
	}
	if appliedVersion < 49 {
		// Kernel logs become a table partitioned by receive day. Converting in
		// place is impossible, and copying millions of retained rows would turn
		// a version upgrade into minutes of blocked writes on the instances this
		// panel targets. Retained logs are time-bounded and already truncated by
		// retention, so the previous rows are set aside under a timestamped
		// legacy name and the empty partitioned table takes over immediately.
		// Janitor reads the age out of that name and drops the copy once the
		// grace period passes.
		//
		// This runs before schemaSQL on purpose: the partitioned table is
		// created with IF NOT EXISTS, so an existing heap table has to move out
		// of the way first, and its indexes have to go with it or the covering
		// index name would already be taken.
		var partitioned bool
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(bool_or(class.relkind = 'p'), false)
			FROM pg_class class
			JOIN pg_namespace namespace ON namespace.oid = class.relnamespace
			WHERE class.relname = 'core_logs' AND namespace.nspname = current_schema()`).Scan(&partitioned); err != nil {
			return fmt.Errorf("inspect core log table kind: %w", err)
		}
		if !partitioned {
			if _, err := tx.Exec(ctx, `DROP INDEX IF EXISTS core_logs_agent_engine_covering_idx`); err != nil {
				return fmt.Errorf("drop previous covering index: %w", err)
			}
			// The single-column recency indexes were only maintained, never
			// read: the store's single read path always filters by engine and
			// orders by id within an agent.
			for _, index := range []string{
				"core_logs_agent_engine_recent_idx",
				"core_logs_agent_recent_idx",
				"core_logs_engine_recent_idx",
				"core_logs_received_idx",
			} {
				if _, err := tx.Exec(ctx, "DROP INDEX IF EXISTS "+index); err != nil {
					return fmt.Errorf("drop superseded core log index %s: %w", index, err)
				}
			}
			// Detach shared sequences such as core_logs_id_seq before moving the
			// heap table aside so dropping the legacy table after the grace period
			// cannot fail with SQLSTATE 2BP01.
			if err := detachLegacyCoreLogSequences(ctx, tx, "core_logs"); err != nil {
				return err
			}
			// Copies left by earlier interrupted attempts are released before
			// this one contributes its own.
			if err := dropLegacyCoreLogTables(ctx, tx); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `ALTER TABLE IF EXISTS core_logs RENAME TO `+
				pgx.Identifier{legacyCoreLogsPrefix + time.Now().UTC().Format("20060102150405")}.Sanitize()); err != nil {
				return fmt.Errorf("set aside previous core logs: %w", err)
			}
		}
	}
	if appliedVersion >= 49 && appliedVersion < 75 {
		if _, err := tx.Exec(ctx, `DROP INDEX IF EXISTS core_logs_agent_engine_covering_idx; DROP INDEX IF EXISTS core_logs_engine_covering_idx`); err != nil {
			return fmt.Errorf("refresh core log covering indexes: %w", err)
		}
	}
	if appliedVersion < 111 {
		if _, err := tx.Exec(ctx, `ALTER TABLE IF EXISTS dashboard_probe_pairs ADD COLUMN IF NOT EXISTS group_name varchar(40) NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("prepare dashboard probe group names: %w", err)
		}
		if err := migrateDashboardProbeGroupsTx(ctx, tx); err != nil {
			return fmt.Errorf("migrate dashboard probe groups: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, schemaSQL); err != nil {
		return fmt.Errorf("apply PostgreSQL schema v%d -> v%d after %s: %w", appliedVersion, currentSchemaVersion, time.Since(started).Round(time.Millisecond), err)
	}
	if appliedVersion < 128 {
		// Seed only metadata. Missing hours (including legacy installs still
		// discovering retained days) are always read from observations.
		if _, err := tx.Exec(ctx, `INSERT INTO client_connection_rollup_hours(agent_id,hour_start)
			SELECT d.agent_id,h FROM generate_series(date_trunc('hour',now(),'UTC')-interval '24 hours',
			date_trunc('hour',now(),'UTC'),interval '1 hour') h
			JOIN client_connection_rollup_days d ON d.day=date_trunc('day',h,'UTC')
			ON CONFLICT DO NOTHING`); err != nil {
			return fmt.Errorf("initialize connection hour rollups: %w", err)
		}
	}
	if appliedVersion < 116 {
		if _, err := tx.Exec(ctx, retireDiagnosticOwnerSQL+`starts_with(ds.owner_id,'usr_')
			AND NOT EXISTS (SELECT 1 FROM panel_users u WHERE u.id=ds.owner_id)`); err != nil {
			return fmt.Errorf("restore diagnostic history for retired accounts: %w", err)
		}
	}
	if appliedVersion < 106 {
		// Keep retained observation scans out of the schema migration.
		if _, err := tx.Exec(ctx, `INSERT INTO client_connection_rollup_scan VALUES (1,'-infinity') ON CONFLICT DO NOTHING`); err != nil {
			return fmt.Errorf("initialize connection rollup discovery: %w", err)
		}
	}
	if appliedVersion < 52 {
		// Legacy selections referred only to a node/engine/tag. Pin them to the
		// deployed configuration before independent user workspaces can replace
		// that service with another user's identically named inbound.
		if _, err := tx.Exec(ctx, `UPDATE substore_sync_items item SET config_id=COALESCE((
			SELECT task.config_id FROM tasks task
			WHERE task.agent_id=item.agent_id AND task.engine=item.engine
			  AND task.action IN ('deploy','import-existing') AND task.status='succeeded'
			ORDER BY task.finished_at DESC,task.created_at DESC,task.id DESC LIMIT 1
		),'') WHERE item.config_id=''`); err != nil {
			return fmt.Errorf("pin legacy Sub-Store configurations: %w", err)
		}
	}
	if appliedVersion < 54 {
		// Legacy nodes and add-node credentials have no trustworthy creator
		// identity; keep them with the administrator instead of guessing an
		// owner from whichever user most recently deployed a configuration.
		if _, err := tx.Exec(ctx, `UPDATE panel_users SET agent_isolation=(role<>'admin')`); err != nil {
			return fmt.Errorf("isolate panel accounts: %w", err)
		}
	}
	if appliedVersion < 55 {
		if err := s.migrateSubStoreBackends(ctx, tx); err != nil {
			return err
		}
		// Legacy port display overrides belong to the exact last deployed
		// configuration, not to the next account that reuses its listener.
		if _, err := tx.Exec(ctx, `INSERT INTO config_client_preferences(config_id,label,value)
			SELECT DISTINCT deployed.config_id,entry.key,entry.value
			FROM (`+latestDeploymentsSQL+`) deployed JOIN agents agent ON agent.id=deployed.agent_id
			JOIN configs config ON config.id=deployed.config_id
			CROSS JOIN LATERAL jsonb_each_text(COALESCE(NULLIF(agent.labels,'null'::jsonb),'{}'::jsonb)) entry
			WHERE entry.key ~ '^client_profile_(name|address|family)_[0-9a-f]{64}$'
			ON CONFLICT DO NOTHING`); err != nil {
			return fmt.Errorf("scope client display preferences: %w", err)
		}
	}
	if appliedVersion < 56 {
		// Pre-consent grants become pending, never silently accepted. Preserve
		// accounting and reservations, but invalidate cached allocation forms
		// and work queued under the former immediate-access model.
		if _, err := tx.Exec(ctx, `UPDATE agents SET sharing_revision=sharing_revision+1
			WHERE id IN(SELECT agent_id FROM agent_shares WHERE status<>'accepted');
			UPDATE panel_users SET agent_access_revision=agent_access_revision+1
			WHERE id IN(SELECT user_id FROM agent_shares WHERE status<>'accepted');
			UPDATE tasks t SET status=CASE WHEN t.status='pending' THEN 'canceled' ELSE 'failed' END,
				error='Agent sharing requires recipient acceptance; previous execution may be unknown',
				finished_at=now(),config_content=NULL,lease_id=NULL
			WHERE t.status IN ('pending','running') AND ((`+unauthorizedTaskPrincipalSQL+`)
				OR EXISTS(SELECT 1 FROM agent_shares s WHERE s.id=t.shared_traffic_id AND s.status<>'accepted'))`); err != nil {
			return fmt.Errorf("require Agent sharing consent: %w", err)
		}
	}
	if appliedVersion < 57 {
		// Legacy grants did not name engines. Do not guess or widen them:
		// owners must allocate engines and recipients must consent again.
		// Retain reservations and cumulative usage. Obsolete host snapshots
		// predate dispatch-time read authorization and cannot be trusted.
		if _, err := tx.Exec(ctx, `UPDATE agent_shares SET engines='{}',
				status=CASE WHEN status='rejected' THEN status ELSE 'pending' END,
				invitation_revision=invitation_revision+1,updated_at=now();
			UPDATE agents SET sharing_revision=sharing_revision+1
				WHERE id IN(SELECT agent_id FROM agent_shares);
			UPDATE panel_users SET agent_access_revision=agent_access_revision+1
				WHERE id IN(SELECT user_id FROM agent_shares);
			UPDATE tasks SET config_content=NULL
				WHERE action IN ('read-config','read-managed-config') AND status NOT IN ('pending','running');
			UPDATE tasks t SET status=CASE WHEN status='running' THEN 'failed' ELSE 'canceled' END,
				error='task authorization upgraded; submit a new task; previous execution may be unknown',
				finished_at=now(),config_content=NULL,lease_id=NULL
				WHERE status IN ('pending','running') AND
					(t.shared_traffic_id<>'' OR t.action IN ('read-config','read-managed-config','import-existing','validate','deploy')
						OR (`+unauthorizedTaskPrincipalSQL+`))`); err != nil {
			return fmt.Errorf("scope shared engines and invalidate obsolete tasks: %w", err)
		}
	}
	if appliedVersion < 58 {
		// Owner-hidden nodes stay invisible to every administrator view while
		// they keep running and accounting. The flag is chosen when the node is
		// added and copied from the enrollment credential on first enrollment.
		if _, err := tx.Exec(ctx, `ALTER TABLE IF EXISTS agents ADD COLUMN IF NOT EXISTS admin_hidden boolean NOT NULL DEFAULT false;
			ALTER TABLE IF EXISTS enrollment_tokens ADD COLUMN IF NOT EXISTS admin_hidden boolean NOT NULL DEFAULT false;`); err != nil {
			return fmt.Errorf("add owner-hidden node flag: %w", err)
		}
	}
	if appliedVersion < 67 {
		if _, err := tx.Exec(ctx, `
			ALTER TABLE client_connections ADD COLUMN IF NOT EXISTS source text NOT NULL DEFAULT 'agent';
			ALTER TABLE client_connection_sources ADD COLUMN IF NOT EXISTS source text NOT NULL DEFAULT 'agent';
			ALTER TABLE client_connections DROP CONSTRAINT IF EXISTS client_connections_transport_check;
			ALTER TABLE client_connections ADD CONSTRAINT client_connections_transport_check CHECK(transport IN ('','tcp','udp'));
			ALTER TABLE client_connections DROP CONSTRAINT IF EXISTS client_connections_local_port_check;
			ALTER TABLE client_connections ADD CONSTRAINT client_connections_local_port_check CHECK(local_port BETWEEN 0 AND 65535);
			INSERT INTO client_connection_log_backfill(id,upper_id)
			SELECT 1,COALESCE(max(id),0) FROM core_logs ON CONFLICT DO NOTHING`); err != nil {
			return fmt.Errorf("prepare panel log connection history: %w", err)
		}
	}
	if appliedVersion < 68 {
		// Rebuild only the derived observations affected by strict access-message
		// parsing. Retained panel logs remain the source of truth; live uploads
		// and the resumable scan share the same parser and upsert key.
		if _, err := tx.Exec(ctx, `
			DELETE FROM client_connections WHERE source='core_logs' AND engine IN ('sing-box','mihomo');
			INSERT INTO client_connection_log_backfill(id,last_id,upper_id)
			SELECT 1,0,COALESCE(max(id),0) FROM core_logs
			ON CONFLICT(id) DO UPDATE SET last_id=0,upper_id=EXCLUDED.upper_id`); err != nil {
			return fmt.Errorf("rebuild validated client source history: %w", err)
		}
	}
	if appliedVersion < 89 {
		if err := s.retireKomariSettings(ctx, tx); err != nil {
			return fmt.Errorf("retire obsolete integration settings: %w", err)
		}
	}
	if appliedVersion < 102 {
		if err := migrateProxyIngressTypes(ctx, tx); err != nil {
			return fmt.Errorf("migrate proxy type authorizations: %w", err)
		}
	}
	if appliedVersion < 110 {
		// Revisit sessions whose deleted participant was cleaned by an older panel.
		if _, err := tx.Exec(ctx, `INSERT INTO agent_deletion_jobs(agent_id)
			SELECT DISTINCT a.id FROM network_diagnostic_sessions d
			JOIN agents a ON a.id IN (d.node1,d.node2)
			WHERE a.revoked_at IS NOT NULL AND d.state IN ('preparing','running','stopping','cleanup_pending')
			ON CONFLICT DO NOTHING`); err != nil {
			return fmt.Errorf("queue orphaned diagnostic cleanup: %w", err)
		}
	}
	if appliedVersion < 120 {
		// A dependent task can also be the last authorization receipt of a
		// manual report. Only the original source marker (or its legacy
		// request ID fallback) identifies a topology run. Never relink new,
		// taskless sessions when schemaSQL is replayed on future upgrades.
		if _, err := tx.Exec(ctx, `
			UPDATE tasks t SET legacy_topology_probe=true
			FROM network_diagnostic_sessions ds
			WHERE t.id=ds.id AND t.action='network-diagnostic' AND NOT t.legacy_topology_probe
			  AND `+diagnosticIsTopologyProbe+`;
			UPDATE network_diagnostic_sessions ds SET dependent_task_id=t.id FROM tasks t
			WHERE ds.id=t.id AND t.legacy_topology_probe AND ds.dependent_task_id IS NULL`); err != nil {
			return fmt.Errorf("separate legacy topology probes from tasks: %w", err)
		}
	}
	if appliedVersion < 124 {
		// Never seed from legacy metrics without a control-plane observation.
		if _, err := tx.Exec(ctx, `UPDATE agents SET web_access_ip=observed_public_ip
			WHERE observed_public_ip_at IS NOT NULL AND observed_public_ip<>'' AND revoked_at IS NULL`); err != nil {
			return fmt.Errorf("initialize observed web access addresses: %w", err)
		}
	}
	if appliedVersion < 125 {
		if _, err := tx.Exec(ctx, `INSERT INTO dashboard_probe_sample_counts(pair_id,retained)
			SELECT pair_id,count(*) FROM dashboard_probe_samples GROUP BY pair_id
			ON CONFLICT(pair_id) DO UPDATE SET retained=excluded.retained`); err != nil {
			return fmt.Errorf("initialize retained probe counts: %w", err)
		}
	}
	if appliedVersion < 126 {
		// Seed only the work list. Decode retained JSON outside the migration,
		// in short batches independent of ingestion and dashboard requests.
		if _, err := tx.Exec(ctx, `INSERT INTO dashboard_probe_rollups(pair_id,bucket)
			SELECT DISTINCT pair_id,date_bin('5 minutes',sampled_at,'epoch') FROM dashboard_probe_samples
			ORDER BY 1,2 ON CONFLICT DO NOTHING`); err != nil {
			return fmt.Errorf("initialize probe history rollups: %w", err)
		}
	}
	if appliedVersion < 130 {
		// Only remove derived samples, never the execution receipts. Match
		// individual directions, not the summary containing user-defined names.
		// The delete trigger adjusts counts and invalidates just the affected spans.
		restart := map[string]string{"state": "failed", "error": core.DiagnosticRestartError}
		if _, err := tx.Exec(ctx, `DELETE FROM dashboard_probe_samples
			WHERE state IN ('failed','canceled') AND (
				forward @> $1::jsonb OR reverse @> $1::jsonb
				OR hops @> jsonb_build_array(jsonb_build_object('forward',$1::jsonb))
				OR hops @> jsonb_build_array(jsonb_build_object('reverse',$1::jsonb))
			)`, restart); err != nil {
			return fmt.Errorf("discard restart-interrupted probe samples: %w", err)
		}
	}
	// Older databases may have a generated FK name. Validate before dropping
	// the original key. Noncanonical imports can span multiple receive times;
	// leave their original integrity check intact and retry on a later upgrade
	// after those logs expire, rather than rewriting timestamps or losing logs.
	if _, err := tx.Exec(ctx, `DO $$
	DECLARE old_fk name;
	BEGIN
		SELECT conname INTO old_fk FROM pg_constraint WHERE conrelid='core_logs'::regclass
			AND confrelid='core_log_batches'::regclass AND contype='f'
			AND conkey=ARRAY[(SELECT attnum FROM pg_attribute WHERE attrelid='core_logs'::regclass AND attname='batch_id')];
		IF old_fk IS NOT NULL THEN
			ALTER TABLE core_logs ADD CONSTRAINT core_logs_batch_received_fk FOREIGN KEY (batch_id,received_at)
				REFERENCES core_log_batches(id,received_at);
			EXECUTE format('ALTER TABLE core_logs DROP CONSTRAINT %I',old_fk);
		END IF;
	EXCEPTION WHEN foreign_key_violation THEN
		RAISE WARNING 'Keeping original batch FK for historical logs with differing receive times';
	END $$`); err != nil {
		return fmt.Errorf("scope core log batch checks to the receive partition: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO qcontrolhub_schema_migrations (version) VALUES ($1)`, currentSchemaVersion); err != nil {
		return fmt.Errorf("record schema migration version: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit schema migration: %w", err)
	}
	slog.Info("PostgreSQL schema migration committed", "from_version", appliedVersion, "to_version", currentSchemaVersion, "elapsed", time.Since(started))
	return nil
}
