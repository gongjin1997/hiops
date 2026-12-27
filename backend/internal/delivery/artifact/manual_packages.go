package artifact

import (
	"hiops/internal/store"
)

const ManualUploadSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `manual_upload (
 app text NOT NULL,actor text NOT NULL,token text NOT NULL,version text NOT NULL,indexed boolean NOT NULL,origin text NOT NULL DEFAULT '',last_hash bytea,
 record_id text,PRIMARY KEY(app,actor,token));
CREATE TABLE ` + store.BootstrapTablePrefix + `manual_part (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,app text NOT NULL,actor text NOT NULL,token text NOT NULL,part_key text,part_index integer,sha bytea NOT NULL,contents bytea NOT NULL,
 FOREIGN KEY(app,actor,token) REFERENCES ` + store.BootstrapTablePrefix + `manual_upload ON DELETE CASCADE,UNIQUE(app,actor,token,part_key));
CREATE INDEX ` + store.BootstrapTablePrefix + `manual_part_order ON ` + store.BootstrapTablePrefix + `manual_part(app,actor,token,seq);
CREATE FUNCTION ` + store.BootstrapTablePrefix + `clean_manual_upload() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.source='ManualUpload' THEN
  DELETE FROM ` + store.BootstrapTablePrefix + `manual_upload WHERE record_id=OLD.id;
  IF NOT EXISTS (SELECT 1 FROM ops_file_t WHERE appid=OLD.appid AND file_url=OLD.file_url) THEN
   DELETE FROM ` + store.BootstrapTablePrefix + `transfer_file WHERE appid=OLD.appid AND pathname='/'||OLD.file_url;
  END IF;
 END IF;
 RETURN OLD;
END $$;
CREATE TRIGGER ` + store.BootstrapTablePrefix + `removed_manual_object AFTER DELETE ON ops_file_t FOR EACH ROW EXECUTE FUNCTION ` + store.BootstrapTablePrefix + `clean_manual_upload();`

// ManualUploadRetentionSchema adds upload session timestamps and an index for
// cleaning up abandoned incomplete chunk sessions after timeout (Migration v130, PerEnvironment: true).
const ManualUploadRetentionSchema = `
ALTER TABLE ` + store.BootstrapTablePrefix + `manual_upload ADD COLUMN IF NOT EXISTS created_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE ` + store.BootstrapTablePrefix + `manual_upload ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS ` + store.BootstrapTablePrefix + `manual_upload_incomplete_idx
 ON ` + store.BootstrapTablePrefix + `manual_upload (updated_at) WHERE record_id IS NULL;
`

// ManualUploadDiskStageSchema moves manual upload part payloads out of PostgreSQL bytea
// into disk-staged files under software.StagingDirectory() (Migration v132, P3-05 audit 5.4 #2).
const ManualUploadDiskStageSchema = `
ALTER TABLE ` + store.BootstrapTablePrefix + `manual_part ADD COLUMN IF NOT EXISTS size_bytes bigint NOT NULL DEFAULT 0;
ALTER TABLE ` + store.BootstrapTablePrefix + `manual_part ADD COLUMN IF NOT EXISTS stage_path text NOT NULL DEFAULT '';
ALTER TABLE ` + store.BootstrapTablePrefix + `manual_part ALTER COLUMN contents SET DEFAULT ''::bytea;
`
