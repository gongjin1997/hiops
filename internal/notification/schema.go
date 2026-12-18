// Package notification owns platform Webhooks, environment subscriptions and
// their transactional delivery outbox.
package notification

// Schema is control-plane migration 176. No rows are imported from retired
// channels, past incidents or executions already in progress.
const Schema = `
CREATE TABLE IF NOT EXISTS notification_channels (
 id text PRIMARY KEY,
 revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
 name text NOT NULL, name_key text NOT NULL UNIQUE,
 kind text NOT NULL CHECK (kind='webhook'),
 enabled boolean NOT NULL,
 purposes text[] NOT NULL CHECK (purposes <@ ARRAY['alert','task']::text[]),
 url_enc bytea, signing_enc bytea,
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK (NOT enabled OR (cardinality(purposes)>0 AND url_enc IS NOT NULL))
);

-- Separate subscription revisions never update the frozen schedule or run.
CREATE UNIQUE INDEX IF NOT EXISTS notification_check_owner ON observe_checks(project_id,id);
CREATE TABLE IF NOT EXISTS notification_bindings (
 -- A check ID may be reused after deletion. Never match an old subscription
 -- by just its source ID and revision.
 instance_id bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
 project_id text NOT NULL,
 purpose text NOT NULL CHECK (purpose IN ('alert','task')),
 source_id text NOT NULL,
 check_id text GENERATED ALWAYS AS (CASE WHEN purpose='alert' THEN source_id END) STORED,
 schedule_id text GENERATED ALWAYS AS (CASE WHEN purpose='task' THEN source_id END) STORED,
 revision bigint NOT NULL CHECK (revision > 0),
 channel_ids text[] NOT NULL, events text[] NOT NULL,
 PRIMARY KEY(project_id,purpose,source_id),
 FOREIGN KEY(project_id,check_id) REFERENCES observe_checks(project_id,id) ON DELETE CASCADE,
 FOREIGN KEY(project_id,schedule_id) REFERENCES flow_schedules(project_id,id) ON DELETE CASCADE,
 CHECK ((cardinality(events)=0)=(cardinality(channel_ids)=0)),
 CHECK ((purpose='alert' AND events <@ ARRAY['triggered','recovered']::text[]) OR
        (purpose='task' AND events <@ ARRAY['succeeded','failed']::text[]))
);

-- Pin the subscription and channel versions at actual task launch. Later
-- subscriptions cannot collect results of earlier runs.
CREATE TABLE IF NOT EXISTS notification_run_targets (
 project_id text NOT NULL, run_id text NOT NULL, schedule_id text NOT NULL,
 binding_instance bigint NOT NULL, binding_revision bigint NOT NULL, channel_id text NOT NULL REFERENCES notification_channels(id),
 channel_revision bigint NOT NULL,
 PRIMARY KEY(project_id,run_id,channel_id),
 FOREIGN KEY(project_id,run_id) REFERENCES flow_runs(project_id,id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS notification_deliveries (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 id text NOT NULL UNIQUE DEFAULT replace(gen_random_uuid()::text,'-',''),
 project_id text NOT NULL DEFAULT '',
 purpose text NOT NULL CHECK(purpose IN ('test','alert','task')),
 source_id text NOT NULL, event text NOT NULL, event_version text NOT NULL,
 binding_instance bigint, binding_revision bigint NOT NULL DEFAULT 0,
 channel_id text NOT NULL REFERENCES notification_channels(id),
 channel_revision bigint NOT NULL,
 request_id text NOT NULL DEFAULT replace(gen_random_uuid()::text,'-',''),
 status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','succeeded','failed','unknown','cancelled')),
 enqueued boolean NOT NULL DEFAULT false, attempts int NOT NULL DEFAULT 0,
 message text NOT NULL DEFAULT '等待发送',
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), finished_at timestamptz,
 UNIQUE(project_id,purpose,source_id,event,event_version,channel_id),
 CHECK ((purpose='test')=(project_id='')),
 CHECK (purpose<>'test' OR status<>'cancelled')
);
CREATE INDEX IF NOT EXISTS notification_due ON notification_deliveries(seq) WHERE NOT enqueued AND status='pending';
CREATE INDEX IF NOT EXISTS notification_test_order ON notification_deliveries(channel_id,channel_revision,seq DESC) WHERE purpose='test';
CREATE INDEX IF NOT EXISTS notification_retention ON notification_deliveries(finished_at,seq) WHERE status<>'pending';

-- Both check finalization and the incident sweep write this same episode.
-- Acknowledgment, manual closure and last_seen updates are not source events.
CREATE OR REPLACE FUNCTION notification_incident_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE action_name text;
BEGIN
 IF TG_OP='INSERT' AND NEW.source_resolved_at IS NULL THEN
   action_name := 'triggered';
 ELSIF TG_OP='UPDATE' AND OLD.source_resolved_at IS NULL AND NEW.source_resolved_at IS NOT NULL THEN
   action_name := 'recovered';
 ELSE
   RETURN NEW;
 END IF;
 INSERT INTO notification_deliveries(project_id,purpose,source_id,event,event_version,binding_instance,binding_revision,channel_id,channel_revision)
 SELECT b.project_id,b.purpose,b.source_id,action_name,NEW.id::text||':'||NEW.revision::text,b.instance_id,b.revision,c.id,c.revision
 FROM notification_bindings b JOIN notification_channels c ON c.id=ANY(b.channel_ids)
 WHERE b.project_id=NEW.project_id AND b.purpose='alert' AND b.source_id=NEW.source_id
   AND action_name=ANY(b.events) AND c.enabled AND b.purpose=ANY(c.purposes)
   AND EXISTS (SELECT 1 FROM observe_checks rule
      WHERE rule.project_id=NEW.project_id AND rule.id=NEW.source_id AND rule.status='active'
        AND ((action_name='triggered' AND rule.consecutive_failures>=rule.alert_after_failures)
          OR (action_name='recovered' AND NEW.first_seen>=rule.created_at AND rule.last_verdict='passed' AND rule.consecutive_failures=0)))
 ON CONFLICT DO NOTHING;
 RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER notification_incident AFTER INSERT OR UPDATE OF source_resolved_at ON observe_incidents
 FOR EACH ROW WHEN (NEW.kind='service_check') EXECUTE FUNCTION notification_incident_event();

CREATE OR REPLACE FUNCTION notification_run_started() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO notification_run_targets(project_id,run_id,schedule_id,binding_instance,binding_revision,channel_id,channel_revision)
 SELECT b.project_id,NEW.workflow_run_id,b.source_id,b.instance_id,b.revision,c.id,c.revision
 FROM notification_bindings b JOIN notification_channels c ON c.id=ANY(b.channel_ids)
 WHERE b.project_id=NEW.project_id AND b.purpose='task' AND b.source_id=NEW.schedule_id
   AND c.enabled AND b.purpose=ANY(c.purposes)
 ON CONFLICT DO NOTHING;
 RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER notification_run_start AFTER INSERT OR UPDATE OF workflow_run_id ON flow_schedule_occurrences
 FOR EACH ROW WHEN (NEW.state='started' AND NEW.workflow_run_id IS NOT NULL)
 EXECUTE FUNCTION notification_run_started();

-- Terminal flow events carry a sequence number even when a failed run is
-- explicitly retried. Skipped, blocked and cancelled runs never deliver.
CREATE OR REPLACE FUNCTION notification_run_finished() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO notification_deliveries(project_id,purpose,source_id,event,event_version,binding_instance,binding_revision,channel_id,channel_revision)
 SELECT t.project_id,b.purpose,t.schedule_id,NEW.action,NEW.run_id||':'||NEW.seq::text,b.instance_id,b.revision,c.id,c.revision
 FROM notification_run_targets t
 JOIN notification_bindings b ON (b.project_id,b.purpose,b.source_id,b.revision)=(t.project_id,'task',t.schedule_id,t.binding_revision)
 JOIN notification_channels c ON (c.id,c.revision)=(t.channel_id,t.channel_revision)
 WHERE t.project_id=NEW.project_id AND t.run_id=NEW.run_id AND NEW.action=ANY(b.events)
   AND b.instance_id=t.binding_instance AND c.id=ANY(b.channel_ids)
   AND c.enabled AND b.purpose=ANY(c.purposes)
 ON CONFLICT DO NOTHING;
 RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER notification_task AFTER INSERT ON flow_events
 FOR EACH ROW WHEN (NEW.step='' AND NEW.action IN ('succeeded','failed')) EXECUTE FUNCTION notification_run_finished();
`

// SMTPSchema is control-plane migration 185. It enables platform SMTP channels
// alongside Webhook and group robots without altering earlier migration checksums.
const SMTPSchema = `
ALTER TABLE notification_channels DROP CONSTRAINT IF EXISTS notification_channels_kind_check;
ALTER TABLE notification_channels ADD CONSTRAINT notification_channels_kind_check
 CHECK(kind IN ('webhook','wecom','dingtalk','feishu','smtp') AND (kind<>'wecom' OR signing_enc IS NULL));
`
