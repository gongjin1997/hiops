package notification

// SnapshotSchema is control-plane migration 180. Capture an allowlist in the
// event transaction. Existing deliveries retain their original wire format.
const SnapshotSchema = `
ALTER TABLE notification_channels DROP CONSTRAINT IF EXISTS notification_channels_kind_check;
ALTER TABLE notification_channels ADD CONSTRAINT notification_channels_kind_check
 CHECK(kind IN ('webhook','wecom','dingtalk','feishu') AND (kind<>'wecom' OR signing_enc IS NULL));
ALTER TABLE notification_deliveries ADD COLUMN IF NOT EXISTS snapshot jsonb;
CREATE TABLE IF NOT EXISTS notification_robot_slots (
 recipient text NOT NULL, reserved_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS notification_robot_recent ON notification_robot_slots(recipient,reserved_at);
CREATE INDEX IF NOT EXISTS notification_robot_expiry ON notification_robot_slots(reserved_at);

CREATE OR REPLACE FUNCTION notification_capture_event() RETURNS trigger LANGUAGE plpgsql AS $$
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
   SELECT left(name,65) INTO env_name FROM env_environments WHERE id=NEW.project_id;
 END IF;
 IF NEW.purpose='alert' THEN
   SELECT jsonb_build_object('occurredAt',coalesce(i.source_resolved_at,i.first_seen),
    'check',jsonb_build_object('id',c.id,'name',left(c.name,65),'type',c.check_type,'executor',c.executor,
     'consecutiveFailures',c.consecutive_failures,'alertAfterFailures',c.alert_after_failures,
     'lastRun',jsonb_build_object('passed',coalesce(r.passed_items,0),'total',coalesce(r.total_items,0)),
     'startedAt',i.first_seen,'recoveredAt',i.source_resolved_at))
   INTO detail
   FROM observe_checks c JOIN observe_incidents i ON i.project_id=c.project_id AND i.source_id=c.id AND i.kind='service_check'
   LEFT JOIN LATERAL (
    SELECT a.passed_items,a.total_items FROM observe_check_runs a
    WHERE a.project_id=c.project_id AND a.finished_at=c.last_run_at
     AND (a.check_id=c.id OR (a.check_id IS NULL AND EXISTS (
       SELECT 1 FROM observe_check_results z WHERE z.run_id=a.id AND z.check_id=c.id)))
    ORDER BY a.id DESC LIMIT 1
   ) r ON true
   WHERE c.project_id=NEW.project_id AND c.id=NEW.source_id
    AND i.id::text=split_part(NEW.event_version,':',1) AND i.revision::text=split_part(NEW.event_version,':',2);
 ELSIF NEW.purpose='task' THEN
   SELECT jsonb_build_object('occurredAt',r.ended_at,
    'task',jsonb_build_object('scheduleId',s.id,'name',left(s.name,65),
     'workflow',jsonb_build_object('id',r.template,'name',left(v.spec->>'name',65),'revision',r.revision),
     'runId',r.id,'trigger',o.trigger_kind,'scheduledAt',o.scheduled_at,'startedAt',r.created_at,'endedAt',r.ended_at,
     'steps',stats.counts,'failedSteps',coalesce(stats.names,'[]'::jsonb)))
   INTO detail
   FROM flow_schedule_occurrences o
   JOIN flow_schedules s ON (s.project_id,s.id)=(o.project_id,o.schedule_id)
   JOIN flow_runs r ON (r.project_id,r.id)=(o.project_id,o.workflow_run_id)
   JOIN flow_versions v ON (v.project_id,v.template,v.revision)=(r.project_id,r.template,r.revision)
   CROSS JOIN LATERAL (
    SELECT jsonb_build_object('total',count(*),'succeeded',count(*) FILTER (WHERE f.state='succeeded'),
      'failed',count(*) FILTER (WHERE f.state='failed'),'skipped',count(*) FILTER (WHERE f.state='skipped'),
      'notRun',count(*) FILTER (WHERE f.state IN ('pending','waiting','running'))) counts,
      jsonb_agg(left(coalesce(nullif(node->>'name',''),f.key),65) ORDER BY pos,f.key) FILTER (WHERE f.state='failed') names
    FROM flow_steps f
    LEFT JOIN jsonb_array_elements(v.spec->'steps') WITH ORDINALITY AS nodes(node,pos) ON node->>'key'=f.key
    WHERE (f.project_id,f.run_id)=(r.project_id,r.id)
   ) stats
   WHERE o.project_id=NEW.project_id AND o.schedule_id=NEW.source_id
     AND o.workflow_run_id=split_part(NEW.event_version,':',1);
 END IF;
 NEW.snapshot := jsonb_build_object('environmentName',coalesce(env_name,''),'site',left(coalesce(site_name,''),65),
   'timeZone',coalesce(nullif(zone_name,''),'Asia/Shanghai'),'base',coalesce(base_url,'')) || coalesce(detail,'{}'::jsonb);
 RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER notification_snapshot BEFORE INSERT OR UPDATE OF snapshot ON notification_deliveries
 FOR EACH ROW EXECUTE FUNCTION notification_capture_event();
`
