#!/usr/bin/env bash
set -euo pipefail
umask 077

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
baseline=${1:-$repo/../baseline}
bundle="$baseline/code/1.9.13.297/liveops-all/ops-model/ops-model-0.0.1-SNAPSHOT.jar"
source_ddl="$baseline/code/1.9.13.301/onekey_deploy/software/liveops/dataFile/gaussdb/1_liveops-hcs-gauss-ddl.sql"
expected=2343f9d7ed59921df616b18dbe15049903eadc999f936d2792c804859d804e90
actual=$(sha256sum "$bundle")
[[ ${actual%% *} == "$expected" ]]

work=$(mktemp -d -t liveops-preparation.XXXXXXXX)
tag=$(basename "$work")
postgres="$tag-pg"
gauss="$tag-gauss"
java_pid=
objects_pid=
cleanup() {
  if [[ -n $java_pid ]]; then kill "$java_pid" 2>/dev/null || true; wait "$java_pid" 2>/dev/null || true; fi
  if [[ -n $objects_pid ]]; then kill "$objects_pid" 2>/dev/null || true; wait "$objects_pid" 2>/dev/null || true; fi
  docker stop --time 3 "$postgres" "$gauss" >/dev/null 2>&1 || true
  find "$work" -depth -delete
}
trap cleanup EXIT

unzip -q "$bundle" 'BOOT-INF/classes/*' 'BOOT-INF/lib/*' -d "$work"
cp_base="$work:$work/BOOT-INF/classes:$work/BOOT-INF/lib/*"
javac -proc:none -cp "$cp_base" -d "$work" "$repo/internal/legacydelivery/testdata/DeliveryOracle.java" "$repo/internal/legacydelivery/testdata/PreparationOracle.java"
python3 - "$source_ddl" "$work/legacy-ddl.sql" <<'PY'
from pathlib import Path
import re, sys
text = Path(sys.argv[1]).read_text()
tables = ('deploy_project','deploy_progress','deploy_service_log','deploy_service_history','deploy_service_list','deploy_config','deploy_parameter_version','deploy_service_specification')
ddl = []
for table in tables:
    match = re.search(r'^CREATE TABLE "?' + table + r'"?\s*\((.*?)^\)', text, re.M | re.S)
    if not match:
        raise ValueError(table)
    ddl.append(match[0] + ';')
if not re.search('PRIMARY KEY', ddl[6], re.I):
    ddl.append('ALTER TABLE deploy_parameter_version ADD PRIMARY KEY (id);')
ddl.append('ALTER TABLE deploy_service_log ADD deploy_level varchar(64);')
Path(sys.argv[2]).write_text('\n'.join(ddl) + '\n')
PY

docker run -d --rm --pull=never --name "$postgres" -e POSTGRES_HOST_AUTH_METHOD=trust -p 127.0.0.1::5432 postgres:16 >/dev/null
docker run -d --rm --pull=never --name "$gauss" --security-opt seccomp=unconfined --shm-size=1g \
  -e 'GS_PASSWORD=LocalPreparation@Oracle42' -p 127.0.0.1::5432 enmotech/opengauss:5.0.3 >/dev/null
gauss_sql=(docker exec -u omm -i --env LD_LIBRARY_PATH=/usr/local/opengauss/lib "$gauss" /usr/local/opengauss/bin/gsql -X -U omm -v ON_ERROR_STOP=1)
wait_for() {
  local deadline=$((SECONDS + 40))
  until "$@" >/dev/null 2>&1; do
    if (( SECONDS >= deadline )); then return 1; fi
    sleep 0.25
  done
}
gauss_initialized() { docker logs "$gauss" 2>&1 | rg -F 'init process complete;' >/dev/null; }
wait_for docker exec "$postgres" pg_isready -U postgres -h 127.0.0.1
wait_for gauss_initialized
wait_for "${gauss_sql[@]}" -d postgres -c 'SELECT 1'
"${gauss_sql[@]}" -d postgres -c "CREATE DATABASE legacy_preparation_oracle DBCOMPATIBILITY='B'" >/dev/null
"${gauss_sql[@]}" -d legacy_preparation_oracle < "$work/legacy-ddl.sql" >/dev/null
"${gauss_sql[@]}" -d legacy_preparation_oracle -c "CREATE USER oracle_runner WITH PASSWORD 'Synthetic@Oracle42'; GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO oracle_runner" >/dev/null
"${gauss_sql[@]}" -d legacy_preparation_oracle < "$repo/internal/legacydelivery/testdata/preparation_fixture.sql" >/dev/null
python3 "$repo/internal/legacydelivery/testdata/object_fixture.py" "$work/object-port" &
objects_pid=$!
wait_for test -s "$work/object-port"
export ORACLE_OBJECT_ENDPOINT
ORACLE_OBJECT_ENDPOINT=$(cat "$work/object-port")
gauss_addr=$(docker port "$gauss" 5432/tcp)
pg_addr=$(docker port "$postgres" 5432/tcp)
cd "$work"
SPRING_DATASOURCE_PASSWORD='Synthetic@Oracle42' java -Duser.timezone=UTC -cp "$cp_base" legacydelivery.oracle.PreparationOracle \
  --server.address=127.0.0.1 --server.port=0 --server.servlet.context-path=/liveops/model/api \
  "--spring.datasource.url=jdbc:opengauss://$gauss_addr/legacy_preparation_oracle" --spring.datasource.username=oracle_runner \
  --spring.datasource.driver-class-name=org.opengauss.Driver '--spring.datasource.druid.validation-query=SELECT 1' \
  --spring.datasource.druid.max-wait=3000 '--mybatis-plus.mapper-locations=classpath:mapper/deploy/*.xml' \
  "--template.runtime.liveops.url=$ORACLE_OBJECT_ENDPOINT/models" --template.runtime.liveops.appid=fixture-app --template.runtime.liveops.userid=fixture-user --template.runtime.query.model.appkey=query --template.runtime.import.model.appkey=import \
  --pageHelper.helperDialect=MySQL --pageHelper.reasonable=true --pageHelper.support-methods-arguments=false \
  --schedule.recent.begin.seconds=5 '--schedule.start.label=核心,CORE' '--service.specification.cpu.parname=spec@%sCPU' \
  '--service.specification.cpu.limit.parname=spec@%sCPULimit' '--service.specification.memory.parname=spec@%sMemory' \
  '--service.specification.memory.limit.parname=spec@%sMemoryLimit' '--service.specification.node.parname=spec@%sReplicas' > "$work/java.log" 2>&1 &
java_pid=$!
if ! wait_for rg -q 'Tomcat started on port' "$work/java.log"; then
  tail -35 "$work/java.log" >&2
  exit 1
fi
http_port=$(sed -n -E 's/.*Tomcat started on port\(s\): ([0-9]+).*/\1/p' "$work/java.log")
cd "$repo"
TZ=UTC LIVEOPS_PREPARATION_JAVA_URL="http://127.0.0.1:$http_port" ORACLE_OBJECT_ENDPOINT="$ORACLE_OBJECT_ENDPOINT" ORACLE_PREPARATION_BOOK="$work/services.xlsx" \
  ORACLE_SPECIFICATION_BOOK="$work/specification.xlsx" \
  LIVEOPS_TEST_DATABASE_URL="postgres://postgres@$pg_addr/postgres?sslmode=disable" go test -race -count=1 -run 'TestPreparation|TestSpecification' -v ./internal/legacydelivery
