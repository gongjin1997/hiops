CREATE TABLE liveops_engineering_runs(
 id text PRIMARY KEY,project text NOT NULL REFERENCES legacy_deploy_project(id) ON DELETE CASCADE,task_key text NOT NULL,
 stage text NOT NULL CHECK(stage IN ('deploy','start','test')),level text NOT NULL,actor text NOT NULL,
 state text NOT NULL DEFAULT 'running' CHECK(state IN ('running','cancelling','success','fail','cancel')),
 started timestamptz NOT NULL DEFAULT clock_timestamp(),ended timestamptz
);
CREATE UNIQUE INDEX liveops_engineering_one_run ON liveops_engineering_runs(task_key) WHERE ended IS NULL;
CREATE TABLE liveops_engineering_items(
 run_id text NOT NULL REFERENCES liveops_engineering_runs(id) ON DELETE CASCADE,service text NOT NULL REFERENCES legacy_deploy_service_log(id) ON DELETE CASCADE,
 position integer NOT NULL,stop_after boolean NOT NULL DEFAULT false,state text NOT NULL DEFAULT 'waiting'
 CHECK(state IN ('waiting','dispatch','watch','held','success','fail','cancel')),inputs jsonb NOT NULL,receipt jsonb NOT NULL DEFAULT '{}',
 due timestamptz NOT NULL DEFAULT clock_timestamp(),deadline timestamptz,detail text NOT NULL DEFAULT '',PRIMARY KEY(run_id,service),UNIQUE(run_id,position)
);
CREATE UNIQUE INDEX liveops_engineering_service_active ON liveops_engineering_items(service) WHERE state IN ('waiting','dispatch','watch','held');
CREATE INDEX liveops_engineering_due ON liveops_engineering_items(due,run_id,position) WHERE state IN ('waiting','dispatch','watch');
CREATE TABLE liveops_engineering_schedules (
 project text PRIMARY KEY REFERENCES legacy_deploy_project(id) ON DELETE CASCADE, actor text NOT NULL, registered timestamptz NOT NULL DEFAULT now()
);

CREATE FUNCTION liveops_engineering_keep_active() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_TABLE_NAME='legacy_deploy_project' THEN
  IF EXISTS(SELECT 1 FROM liveops_engineering_runs WHERE project=OLD.id AND ended IS NULL) THEN
   RAISE EXCEPTION '交付工程还有未终结的任务' USING ERRCODE='23503';
  END IF;
 ELSE
  IF EXISTS(SELECT 1 FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id WHERE i.service=OLD.id AND r.ended IS NULL) THEN
   RAISE EXCEPTION '服务仍属于执行中的交付任务' USING ERRCODE='23503';
  END IF;
 END IF;
 RETURN OLD;
END $$;
CREATE TRIGGER liveops_keep_active_engineering BEFORE DELETE ON legacy_deploy_project FOR EACH ROW EXECUTE FUNCTION liveops_engineering_keep_active();
CREATE TRIGGER liveops_keep_active_service BEFORE DELETE ON legacy_deploy_service_log FOR EACH ROW EXECUTE FUNCTION liveops_engineering_keep_active();
