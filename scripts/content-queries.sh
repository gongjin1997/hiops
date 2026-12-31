# 由 backup 和 restore 引入：从数据库读出要一起备份、恢复的软件文件清单。
write_content_metadata() {
  local database="$1" ready="$2" importing="$3" release="$4"
  docker exec "$db" psql -X -Atq -v ON_ERROR_STOP=1 -U hiops -d "$database" -c "SELECT coalesce(json_agg(json_build_object(
   'product', v.product, 'version', v.version,
   'sha256', lower(a.sha256), 'sizeBytes', a.size_bytes,
   'storageLocation', a.storage_location
  ) ORDER BY v.product, v.version, a.artifact_id), '[]'::json)
  FROM delivery_product_versions v
  JOIN delivery_version_artifacts a ON a.version_id = v.id
  WHERE v.status='ready'" > "$ready"
  docker exec "$db" psql -X -Atq -v ON_ERROR_STOP=1 -U hiops -d "$database" -c "SELECT coalesce(json_agg(json_build_object(
   'product', v.product, 'version', v.version
  ) ORDER BY v.product, v.version), '[]'::json)
  FROM delivery_product_versions v
  WHERE v.status='importing'" > "$importing"
  docker exec -i "$db" psql -X -Atq -v ON_ERROR_STOP=1 -U hiops -d "$database" <<'SQL' > "$release"
SELECT coalesce(json_agg(json_build_object(
  'environmentId', environment_id,
  'id', id,
  'digest', lower(digest),
  'sizeBytes', size_bytes,
  'storageLocation', storage_location,
  'hasBody', body IS NOT NULL
) ORDER BY environment_id, id), '[]'::json)
FROM public.software_artifacts
WHERE artifact_type = 'release' AND storage_kind = 'local';
SQL
}
