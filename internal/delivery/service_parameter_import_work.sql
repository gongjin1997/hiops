LOCK TABLE liveops_service_parameter_import IN ACCESS EXCLUSIVE MODE;

CREATE TABLE liveops_service_parameter_import_work (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 project text NOT NULL REFERENCES legacy_deploy_project(id) ON DELETE CASCADE,
 file_path text NOT NULL, version text NOT NULL, actor text NOT NULL,
 environment text, application text, source_binding text,
 lease text, expires timestamptz,
 is_head boolean NOT NULL DEFAULT false,
 UNIQUE(project,file_path),
 CHECK (num_nonnulls(environment,application,source_binding) IN (0,3)),
 CHECK (environment <> '' AND application <> '' AND source_binding <> ''),
 CHECK ((lease IS NULL) = (expires IS NULL))
);
CREATE INDEX liveops_service_parameter_import_project_head ON liveops_service_parameter_import_work(project,id);
CREATE UNIQUE INDEX liveops_service_parameter_import_one_head ON liveops_service_parameter_import_work(project) WHERE is_head;
CREATE INDEX liveops_service_parameter_import_head_order ON liveops_service_parameter_import_work(id) WHERE is_head;

-- Move the old backlog in its original order and derive its heads in one
-- statement. For a migration there are no concurrent inserts into this table.
WITH legacy AS (
 DELETE FROM liveops_service_parameter_import RETURNING id,project,file_path,version,actor
)
INSERT INTO liveops_service_parameter_import_work(project,file_path,version,actor,is_head)
 SELECT project,file_path,version,actor,row_number() OVER(PARTITION BY project ORDER BY id)=1
 FROM legacy ORDER BY id;

CREATE FUNCTION liveops_refresh_service_parameter_import_heads() RETURNS trigger
 LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
 changed record;
 earliest bigint;
 current_head bigint;
BEGIN
 FOR changed IN
   SELECT project,min(id) AS first_id FROM changed_parameter_import_rows
   WHERE TG_OP = 'INSERT' OR is_head GROUP BY project ORDER BY project
 LOOP
   -- Application writers already serialize on the progress row. Also serialize
   -- queue repairs that insert or delete a project head directly.
   PERFORM pg_advisory_xact_lock(hashtextextended('liveops:parameter-import-head:' || TG_TABLE_SCHEMA || ':' || changed.project, 0));
   SELECT id INTO current_head FROM liveops_service_parameter_import_work
   WHERE project=changed.project AND is_head;
   IF TG_OP = 'INSERT' THEN
     earliest := changed.first_id;
     IF current_head <= earliest THEN
       CONTINUE;
     END IF;
   ELSE
     SELECT id INTO earliest FROM liveops_service_parameter_import_work
     WHERE project=changed.project ORDER BY id LIMIT 1 FOR UPDATE;
     IF current_head IS NOT DISTINCT FROM earliest THEN
       CONTINUE;
     END IF;
   END IF;
   IF current_head IS NOT NULL THEN
     UPDATE liveops_service_parameter_import_work SET is_head=false WHERE id=current_head;
   END IF;
   UPDATE liveops_service_parameter_import_work SET is_head=true WHERE id=earliest;
 END LOOP;
 RETURN NULL;
END $$;

CREATE TRIGGER liveops_refresh_service_parameter_import_after_insert AFTER INSERT ON liveops_service_parameter_import_work
REFERENCING NEW TABLE AS changed_parameter_import_rows FOR EACH STATEMENT EXECUTE FUNCTION liveops_refresh_service_parameter_import_heads();
CREATE TRIGGER liveops_refresh_service_parameter_import_after_delete AFTER DELETE ON liveops_service_parameter_import_work
REFERENCING OLD TABLE AS changed_parameter_import_rows FOR EACH STATEMENT EXECUTE FUNCTION liveops_refresh_service_parameter_import_heads();

CREATE FUNCTION liveops_bridge_service_parameter_import() RETURNS trigger
 LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
 IF TG_WHEN = 'BEFORE' THEN
   INSERT INTO liveops_service_parameter_import_work(project,file_path,version,actor)
   VALUES(NEW.project,NEW.file_path,NEW.version,NEW.actor)
   ON CONFLICT(project,file_path) DO NOTHING;
   IF NOT FOUND THEN
     RETURN NULL;
   END IF;
   RETURN NEW;
 END IF;
 -- Preserve the old INSERT row count without making the row visible to any
 -- old worker, including one that began polling before the upgrade.
 DELETE FROM liveops_service_parameter_import WHERE id=NEW.id;
 RETURN NULL;
END $$;

CREATE TRIGGER liveops_bridge_service_parameter_import_accept BEFORE INSERT ON liveops_service_parameter_import
FOR EACH ROW EXECUTE FUNCTION liveops_bridge_service_parameter_import();
CREATE TRIGGER liveops_bridge_service_parameter_import_hide AFTER INSERT ON liveops_service_parameter_import
FOR EACH ROW EXECUTE FUNCTION liveops_bridge_service_parameter_import();
