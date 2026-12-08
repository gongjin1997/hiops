package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/delivery"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

// Older workers claim only queued/running. The constraint also prevents an
// older API from overwriting an accepted snapshot during a rolling upgrade.
const engineeringValidationSnapshotSchema = `
ALTER TABLE ` + store.LegacyTablePrefix + `engineering_template_work ADD COLUMN IF NOT EXISTS validation_inputs bytea;
ALTER TABLE ` + store.LegacyTablePrefix + `engineering_template_work DROP CONSTRAINT IF EXISTS ` + store.LegacyTablePrefix + `engineering_template_work_state_check;
ALTER TABLE ` + store.LegacyTablePrefix + `engineering_template_work DROP CONSTRAINT IF EXISTS ` + store.LegacyTablePrefix + `engineering_work_input_state;
ALTER TABLE ` + store.LegacyTablePrefix + `engineering_template_work ADD CONSTRAINT ` + store.LegacyTablePrefix + `engineering_work_input_state CHECK (
 (state IN ('queued','running','done','unknown') AND validation_inputs IS NULL)
 OR (operation='validate' AND state IN ('snapshot_queued','snapshot_running') AND validation_inputs IS NOT NULL));
CREATE TABLE IF NOT EXISTS ` + store.LegacyTablePrefix + `engineering_snapshot_key (
 singleton boolean PRIMARY KEY CHECK(singleton), material bytea NOT NULL CHECK(octet_length(material)=32));
INSERT INTO ` + store.LegacyTablePrefix + `engineering_snapshot_key(singleton,material) VALUES(true,
 sha256(uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid()))) ON CONFLICT(singleton) DO NOTHING;
`

const validationInstallationKey = objectstore.WorkInputInstallationKey

func (s *Server) validationBinding(project, template, acceptance, actor string) string {
	return strings.Join([]string{"engineering-validation-v1", s.legacyProject(), s.legacyAppID(), project, template, acceptance, actor}, "\x00")
}

func (s *Server) capturedValidationInputs(ctx context.Context, job engineeringTemplateWork) (delivery.TemplateServiceSnapshot, error) {
	if len(job.snapshot) == 0 {
		return nil, errors.New("模板校验快照为空")
	}
	raw, err := objectstore.OpenWorkInput(ctx, s.DB, s.options.Delivery.CredentialKey,
		s.validationBinding(job.project, job.key, job.signature, job.actor), job.snapshot)
	if errors.Is(err, objectstore.ErrWorkInputEnvelope) {
		return nil, errors.New("不支持的模板校验快照格式")
	}
	if errors.Is(err, objectstore.ErrCredentialKey) {
		return nil, basicInvalid("无法读取本次校验的参数快照")
	}
	if err != nil {
		return nil, err
	}
	var inputs delivery.TemplateServiceSnapshot
	if err := json.Unmarshal([]byte(raw), &inputs); err != nil || inputs == nil {
		return nil, basicInvalid("本次校验的参数快照无效")
	}
	return inputs, nil
}

// The progress row is locked by the caller. A concurrent worker can claim a
// pending row, but cannot publish a terminal receipt without that same lock.
func (s *Server) captureValidationWork(ctx context.Context, tx *sql.Tx, project, actor string, rows []portalInput) error {
	mappings := make([]string, 0, len(rows))
	for _, row := range rows {
		mappings = append(mappings, portalText(row, "mapping"))
	}
	inputs, err := delivery.CaptureTemplateServiceParameters(ctx, tx, s.legacyAppID(), mappings)
	if err != nil {
		return err
	}
	key, err := objectstore.SelectWorkInputKey(ctx, tx, s.options.Delivery.CredentialKey)
	if err != nil {
		return err
	}
	// Many selected templates can share one mapping. Encode its snapshot
	// once, then bind each ciphertext to its individual acceptance.
	encoded := make(map[string]string, len(inputs))
	for mapping, values := range inputs {
		body, err := json.Marshal(values)
		if err != nil {
			return err
		}
		encoded[mapping] = string(body)
	}
	for chunk := range slices.Chunk(rows, 64) {
		ids, acceptances, metadata := make([]string, len(chunk)), make([]string, len(chunk)), make([]string, len(chunk))
		sealed := make(pq.ByteaArray, len(chunk))
		for i, row := range chunk {
			id, acceptance := portalText(row, "id"), uid()
			input, err := key.Seal(s.validationBinding(project, id, acceptance, actor), encoded[portalText(row, "mapping")])
			if err != nil {
				return basicInvalid("无法保存本次校验的参数快照")
			}
			meta := portalInput{}
			for _, field := range []string{"id", "name", "version", "appid", "deployType", "templateType", "mapping"} {
				if v, ok := row[field]; ok {
					meta[field] = v
				}
			}
			requested, err := json.Marshal(meta)
			if err != nil {
				return err
			}
			ids[i], acceptances[i], metadata[i], sealed[i] = id, acceptance, string(requested), input
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`engineering_template_work
 (project,operation,entry_key,signature,requested,actor,state,validation_inputs)
 SELECT $1,'validate',x.id,x.signature,x.requested::jsonb,$2,'snapshot_queued',x.sealed
 FROM unnest($3::text[],$4::text[],$5::text[],$6::bytea[]) AS x(id,signature,requested,sealed)
 ON CONFLICT(project,operation,entry_key) DO UPDATE SET signature=excluded.signature,
 requested=excluded.requested,actor=excluded.actor,state=excluded.state,validation_inputs=excluded.validation_inputs,
 result=NULL,lease=NULL,expires=NULL,created=clock_timestamp()`, project, actor, pq.Array(ids), pq.Array(acceptances), pq.Array(metadata), sealed)
		if err != nil {
			return err
		}
	}
	return nil
}
