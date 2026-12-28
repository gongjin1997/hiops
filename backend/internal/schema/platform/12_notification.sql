-- 通知：渠道、绑定和发送。发送记录由告警和编排的触发器写入。

-- 通知渠道，地址和密钥加密。
CREATE TABLE notification_channels (
 id text PRIMARY KEY,
 revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
 name text NOT NULL,
 name_key text NOT NULL UNIQUE,
 kind text NOT NULL,
 enabled boolean NOT NULL,
 purposes text[] NOT NULL CHECK (purposes <@ ARRAY['alert','task']),
 url_enc bytea,
 signing_enc bytea,
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK (NOT enabled OR (cardinality(purposes) > 0 AND url_enc IS NOT NULL)),
 CHECK (kind IN ('webhook','wecom','dingtalk','feishu','smtp') AND (kind <> 'wecom' OR signing_enc IS NULL))
);

-- 哪条检查、哪个计划，发到哪些渠道。
CREATE TABLE notification_bindings (
 instance_id bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
 environment_id text,
 purpose text CHECK (purpose IN ('alert','task')),
 source_id text,
 check_id text GENERATED ALWAYS AS (CASE WHEN purpose = 'alert' THEN source_id END) STORED,
 schedule_id text GENERATED ALWAYS AS (CASE WHEN purpose = 'task' THEN source_id END) STORED,
 revision bigint NOT NULL CHECK (revision > 0),
 channel_ids text[] NOT NULL,
 events text[] NOT NULL,
 PRIMARY KEY (environment_id, purpose, source_id),
 FOREIGN KEY (environment_id, check_id) REFERENCES observe_checks(environment_id, id) ON DELETE CASCADE,
 FOREIGN KEY (environment_id, schedule_id) REFERENCES flow_schedules ON DELETE CASCADE,
 CHECK ((cardinality(events) = 0) = (cardinality(channel_ids) = 0)),
 CHECK ((purpose = 'alert' AND events <@ ARRAY['triggered','recovered']) OR (purpose = 'task' AND events <@ ARRAY['succeeded','failed']))
);

-- 每一次发送，内容在写入时定下来。
CREATE TABLE notification_deliveries (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 id text NOT NULL DEFAULT replace(gen_random_uuid()::text,'-','') UNIQUE,
 environment_id text NOT NULL DEFAULT '',
 purpose text NOT NULL CHECK (purpose IN ('test','alert','task')),
 source_id text NOT NULL,
 event text NOT NULL,
 event_version text NOT NULL,
 binding_instance bigint,
 binding_revision bigint NOT NULL DEFAULT 0,
 channel_id text NOT NULL REFERENCES notification_channels,
 channel_revision bigint NOT NULL,
 request_id text NOT NULL DEFAULT replace(gen_random_uuid()::text,'-',''),
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','succeeded','failed','unknown','cancelled')),
 enqueued boolean NOT NULL DEFAULT false,
 attempts integer NOT NULL DEFAULT 0,
 message text NOT NULL DEFAULT '等待发送',
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 finished_at timestamptz,
 snapshot jsonb,
 UNIQUE (environment_id, purpose, source_id, event, event_version, channel_id),
 CHECK ((purpose = 'test') = (environment_id = '')),
 CHECK (purpose <> 'test' OR status <> 'cancelled')
);
CREATE INDEX ON notification_deliveries (seq) WHERE NOT enqueued AND status = 'pending';
CREATE INDEX ON notification_deliveries (finished_at, seq) WHERE status <> 'pending';
CREATE INDEX ON notification_deliveries (channel_id, channel_revision, seq DESC) WHERE purpose = 'test';

-- 一次定时运行要通知哪些渠道，开始时就定好。
CREATE TABLE notification_run_targets (
 environment_id text,
 run_id text,
 schedule_id text NOT NULL,
 binding_instance bigint NOT NULL,
 binding_revision bigint NOT NULL,
 channel_id text REFERENCES notification_channels,
 channel_revision bigint NOT NULL,
 PRIMARY KEY (environment_id, run_id, channel_id),
 FOREIGN KEY (environment_id, run_id) REFERENCES flow_runs ON DELETE CASCADE
);

-- 群机器人的发送频率限制。
CREATE TABLE notification_robot_slots (
 recipient text NOT NULL,
 reserved_at timestamptz NOT NULL
);
CREATE INDEX ON notification_robot_slots (reserved_at);
CREATE INDEX ON notification_robot_slots (recipient, reserved_at);

CREATE FUNCTION notification_capture_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 site_name text;
 zone_name text;
 base_url text;
 env_name text;
 detail jsonb;
BEGIN
 IF TG_OP='UPDATE' THEN
   RAISE EXCEPTION 'notification snapshot is immutable';
 END IF;
 SELECT max(value #>> '{}') FILTER (WHERE key='site.name'),
        max(value #>> '{}') FILTER (WHERE key='site.timezone'),
        max(value #>> '{}') FILTER (WHERE key='server.external_url')
 INTO site_name,zone_name,base_url FROM system_settings
 WHERE key IN ('site.name','site.timezone','server.external_url') AND jsonb_typeof(value)='string';
 -- Never store a URL carrying userinfo, query credentials or a fragment.
 IF NEW.purpose='test' OR base_url !~ '^https?://[^/@?#[:space:]]+(/[^?#[:space:]]*)?$' THEN
   base_url := NULL;
 END IF;
 IF NEW.purpose='test' THEN
   SELECT jsonb_build_object('channel',left(c.name,65),'occurredAt',NEW.created_at)
    INTO detail FROM notification_channels c WHERE c.id=NEW.channel_id AND c.revision=NEW.channel_revision;
 ELSE
   SELECT left(name,65) INTO env_name FROM env_environments WHERE id=NEW.environment_id;
 END IF;
 IF NEW.purpose='alert' THEN
   SELECT jsonb_build_object('occurredAt',coalesce(i.source_resolved_at,i.first_seen),
    'check',jsonb_build_object('id',c.id,'name',left(c.name,65),'type',c.check_type,'executor',c.executor,
     'consecutiveFailures',c.consecutive_failures,'alertAfterFailures',c.alert_after_failures,
     'lastRun',jsonb_build_object('passed',coalesce(r.passed_items,0),'total',coalesce(r.total_items,0)),
     'startedAt',i.first_seen,'recoveredAt',i.source_resolved_at))
   INTO detail
   FROM observe_checks c JOIN observe_incidents i ON i.environment_id=c.environment_id AND i.source_id=c.id AND i.kind='service_check'
   LEFT JOIN LATERAL (
    SELECT a.passed_items,a.total_items FROM observe_check_runs a
    WHERE a.environment_id=c.environment_id AND a.finished_at=c.last_run_at
     AND (a.check_id=c.id OR (a.check_id IS NULL AND EXISTS (
       SELECT 1 FROM observe_check_results z WHERE z.run_id=a.id AND z.check_id=c.id)))
    ORDER BY a.id DESC LIMIT 1
   ) r ON true
   WHERE c.environment_id=NEW.environment_id AND c.id=NEW.source_id
    AND i.id::text=split_part(NEW.event_version,':',1) AND i.revision::text=split_part(NEW.event_version,':',2);
 ELSIF NEW.purpose='task' THEN
   SELECT jsonb_build_object('occurredAt',r.ended_at,
    'task',jsonb_build_object('scheduleId',s.id,'name',left(s.name,65),
     'workflow',jsonb_build_object('id',r.template,'name',left(v.spec->>'name',65),'revision',r.revision),
     'runId',r.id,'trigger',o.trigger_kind,'scheduledAt',o.scheduled_at,'startedAt',r.created_at,'endedAt',r.ended_at,
     'steps',stats.counts,'failedSteps',coalesce(stats.names,'[]'::jsonb)))
   INTO detail
   FROM flow_schedule_occurrences o
   JOIN flow_schedules s ON (s.environment_id,s.id)=(o.environment_id,o.schedule_id)
   JOIN flow_runs r ON (r.environment_id,r.id)=(o.environment_id,o.workflow_run_id)
   JOIN flow_versions v ON (v.environment_id,v.template,v.revision)=(r.environment_id,r.template,r.revision)
   CROSS JOIN LATERAL (
    SELECT jsonb_build_object('total',count(*),'succeeded',count(*) FILTER (WHERE f.state='succeeded'),
      'failed',count(*) FILTER (WHERE f.state='failed'),'skipped',count(*) FILTER (WHERE f.state='skipped'),
      'notRun',count(*) FILTER (WHERE f.state IN ('pending','waiting','running'))) counts,
      jsonb_agg(left(coalesce(nullif(node->>'name',''),f.key),65) ORDER BY pos,f.key) FILTER (WHERE f.state='failed') names
    FROM flow_steps f
    LEFT JOIN jsonb_array_elements(v.spec->'steps') WITH ORDINALITY AS nodes(node,pos) ON node->>'key'=f.key
    WHERE (f.environment_id,f.run_id)=(r.environment_id,r.id)
   ) stats
   WHERE o.environment_id=NEW.environment_id AND o.schedule_id=NEW.source_id
     AND o.workflow_run_id=split_part(NEW.event_version,':',1);
 END IF;
 NEW.snapshot := jsonb_build_object('environmentName',coalesce(env_name,''),'site',left(coalesce(site_name,''),65),
   'timeZone',coalesce(nullif(zone_name,''),'Asia/Shanghai'),'base',coalesce(base_url,'')) || coalesce(detail,'{}'::jsonb);
 RETURN NEW;
END $$;
CREATE TRIGGER notification_snapshot BEFORE INSERT OR UPDATE OF snapshot ON notification_deliveries FOR EACH ROW EXECUTE FUNCTION notification_capture_event();

CREATE FUNCTION notification_run_finished() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO notification_deliveries(environment_id,purpose,source_id,event,event_version,binding_instance,binding_revision,channel_id,channel_revision)
 SELECT t.environment_id,b.purpose,t.schedule_id,NEW.action,NEW.run_id||':'||NEW.seq::text,b.instance_id,b.revision,c.id,c.revision
 FROM notification_run_targets t
 JOIN notification_bindings b ON (b.environment_id,b.purpose,b.source_id,b.revision)=(t.environment_id,'task',t.schedule_id,t.binding_revision)
 JOIN notification_channels c ON (c.id,c.revision)=(t.channel_id,t.channel_revision)
 WHERE t.environment_id=NEW.environment_id AND t.run_id=NEW.run_id AND NEW.action=ANY(b.events)
   AND b.instance_id=t.binding_instance AND c.id=ANY(b.channel_ids)
   AND c.enabled AND b.purpose=ANY(c.purposes)
 ON CONFLICT DO NOTHING;
 RETURN NEW;
END $$;
CREATE TRIGGER notification_task AFTER INSERT ON flow_events FOR EACH ROW WHEN (NEW.step = '' AND NEW.action IN ('succeeded','failed')) EXECUTE FUNCTION notification_run_finished();

CREATE FUNCTION notification_run_started() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO notification_run_targets(environment_id,run_id,schedule_id,binding_instance,binding_revision,channel_id,channel_revision)
 SELECT b.environment_id,NEW.workflow_run_id,b.source_id,b.instance_id,b.revision,c.id,c.revision
 FROM notification_bindings b JOIN notification_channels c ON c.id=ANY(b.channel_ids)
 WHERE b.environment_id=NEW.environment_id AND b.purpose='task' AND b.source_id=NEW.schedule_id
   AND c.enabled AND b.purpose=ANY(c.purposes)
 ON CONFLICT DO NOTHING;
 RETURN NEW;
END $$;
CREATE TRIGGER notification_run_start AFTER INSERT OR UPDATE OF workflow_run_id ON flow_schedule_occurrences FOR EACH ROW WHEN (NEW.state = 'started' AND NEW.workflow_run_id IS NOT NULL) EXECUTE FUNCTION notification_run_started();

CREATE FUNCTION notification_incident_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE action_name text;
BEGIN
 IF TG_OP='INSERT' AND NEW.source_resolved_at IS NULL THEN
   action_name := 'triggered';
 ELSIF TG_OP='UPDATE' AND OLD.source_resolved_at IS NULL AND NEW.source_resolved_at IS NOT NULL THEN
   action_name := 'recovered';
 ELSE
   RETURN NEW;
 END IF;
 INSERT INTO notification_deliveries(environment_id,purpose,source_id,event,event_version,binding_instance,binding_revision,channel_id,channel_revision)
 SELECT b.environment_id,b.purpose,b.source_id,action_name,NEW.id::text||':'||NEW.revision::text,b.instance_id,b.revision,c.id,c.revision
 FROM notification_bindings b JOIN notification_channels c ON c.id=ANY(b.channel_ids)
 WHERE b.environment_id=NEW.environment_id AND b.purpose='alert' AND b.source_id=NEW.source_id
   AND action_name=ANY(b.events) AND c.enabled AND b.purpose=ANY(c.purposes)
   AND EXISTS (SELECT 1 FROM observe_checks rule
      WHERE rule.environment_id=NEW.environment_id AND rule.id=NEW.source_id AND rule.status='active'
        AND ((action_name='triggered' AND rule.consecutive_failures>=rule.alert_after_failures)
          OR (action_name='recovered' AND NEW.first_seen>=rule.created_at AND rule.last_verdict='passed' AND rule.consecutive_failures=0)))
 ON CONFLICT DO NOTHING;
 RETURN NEW;
END $$;
CREATE TRIGGER notification_incident AFTER INSERT OR UPDATE OF source_resolved_at ON observe_incidents FOR EACH ROW WHEN (NEW.kind = 'service_check') EXECUTE FUNCTION notification_incident_event();
