# 由 backup 和 restore 引入：从数据库读出要一起备份、恢复的软件文件清单。
# 数据库须为 V197 及以后；V202 删掉了产品版本的归属和格式列，两种结构都能读。
write_content_metadata() {
  local database="$1" ready="$2" importing="$3" release="$4"
  local shared="coalesce(to_jsonb(v)->>'scope','platform')='platform' AND coalesce(to_jsonb(v)->>'format_version','2')='2'"
  docker exec "$db" psql -X -Atq -v ON_ERROR_STOP=1 -U hiops -d "$database" -c "SELECT coalesce(json_agg(json_build_object(
   'product', v.product, 'version', v.version, 'artifactId', a.artifact_id,
   'relPath', a.rel_path, 'sha256', lower(a.sha256), 'sizeBytes', a.size_bytes,
   'storageLocation', a.storage_location
  ) ORDER BY v.product, v.version, a.artifact_id), '[]'::json)
  FROM delivery_product_versions v
  JOIN delivery_version_artifacts a ON a.version_id = v.id
  WHERE $shared AND v.status='ready' AND a.transferred" > "$ready"
  docker exec "$db" psql -X -Atq -v ON_ERROR_STOP=1 -U hiops -d "$database" -c "SELECT coalesce(json_agg(json_build_object(
   'product', v.product, 'version', v.version
  ) ORDER BY v.product, v.version), '[]'::json)
  FROM delivery_product_versions v
  WHERE $shared AND v.status='importing'" > "$importing"
  docker exec -i "$db" psql -X -Atq -v ON_ERROR_STOP=1 -U hiops -d "$database" <<'SQL' > "$release"
CREATE TEMP TABLE _hiops_rel_art (
  schema_name text NOT NULL,
  env_id text NOT NULL,
  project_id text NOT NULL,
  id text NOT NULL,
  digest text NOT NULL,
  size_bytes bigint NOT NULL,
  storage_location text NOT NULL,
  has_body boolean NOT NULL
);
DO $$
DECLARE
  rec record;
BEGIN
  FOR rec IN SELECT e.environment_id, e.namespace FROM public.env_storages e
    JOIN pg_namespace n ON n.nspname = e.namespace ORDER BY e.environment_id LOOP
    EXECUTE format($q$
      INSERT INTO _hiops_rel_art(schema_name, env_id, project_id, id, digest, size_bytes, storage_location, has_body)
      SELECT %L, %L, coalesce(project_id, ''), id, lower(coalesce(digest, '')),
             coalesce(size_bytes, -1), coalesce(storage_location, ''), (body IS NOT NULL)
      FROM %I.software_artifacts
      WHERE artifact_type = 'release' AND storage_kind = 'local'
    $q$, rec.namespace, rec.environment_id, rec.namespace);
  END LOOP;
END $$;
SELECT coalesce(json_agg(json_build_object(
  'schema', schema_name,
  'envId', env_id,
  'projectId', project_id,
  'id', id,
  'digest', digest,
  'sizeBytes', size_bytes,
  'storageLocation', storage_location,
  'hasBody', has_body
) ORDER BY env_id, id), '[]'::json)
FROM _hiops_rel_art;
SQL
}
