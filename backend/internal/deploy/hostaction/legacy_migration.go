package hostaction

// LegacyAggregateStepsSchema (Migration v187, PerEnvironment: true, D27 / 审计 D 第 7 条)
// 将存量部署模板与组件模板中可唯一确定且无损映射的旧 fileOps、userOps 聚合步骤
// 转换为 5.15 具体主机步骤类型（copyFile / deleteFile / sedProfile / uncompress /
// updatePermissions / addGroup / delGroup / addUser / delUser / updateUser）。
//
// 约束：
//   - 仅使用匿名 DO 块和当前环境 schema 内的 SELECT/UPDATE，不创建函数、扩展或跨 schema 对象，
//     普通最小权限数据库账号即可执行。
//   - 仅当目标 5.15 类型唯一确定且所有属性可无损映射（无未知/自定义/扩展字段、无别名冲突、
//     无混合行类型、无歧义操作）时才改写；任何歧义或含扩展属性的步骤保持原字节不动，
//     由运行期继续拒绝（422）并保留原值。
//   - 仅改写 deploy_templates（dp_appmodel_t、dp_component_t、ops_component_template_t）与
//     deploy_template_versions.payload->'versions'；不改写不可变历史归档 v1Revisions。
//   - 重复执行幂等（仅在 payload 实际变化时执行 UPDATE）。
const LegacyAggregateStepsSchema = `
DO $v187$
DECLARE
  rec record;
  st jsonb;
  new_st jsonb;
  new_steps jsonb;
  steps_changed boolean;
  step_idx integer;

  has_step_type boolean;
  raw_kind text;
  meta jsonb;
  attrs jsonb;
  k text;
  v jsonb;

  v_hosts jsonb;
  v_exec_user jsonb;

  disc_key text;
  disc_count integer;
  disc_val text;
  target_type text;

  raw_rows jsonb;
  row_obj jsonb;
  row_idx integer;
  row_inferred text;
  norm_rows jsonb;
  norm_row jsonb;
  new_attrs jsonb;
  valid_step boolean;

  c1 integer;
  c2 integer;
  c3 integer;
  v1 text;
  v2 text;
  v3 text;
  v_group text;

  c_meta_flat constant text[] := ARRAY[
    'stepName','key','disable','dependsOn','policy','timeOut','sourceComponent',
    'stepId','id','description','descInfo','stepDesc','position','isError','updatedAt','createdAt'
  ];
  c_outer_nested constant text[] := ARRAY[
    'type','name','key','disable','dependsOn','policy','timeOut','sourceComponent','config',
    'stepId','id','description','descInfo','stepDesc','position','isError','updatedAt','createdAt'
  ];
  c_forbidden_lower constant text[] := ARRAY[
    'script','scriptcontent','scriptid','scriptdigest','scriptparams','params',
    'exportparams','outparam','outputs','command','homedir',
    'steptype','type','config','name','stepname','key','policy','dependson',
    'disable','disabled','timeout','sourcecomponent'
  ];
  c_disc_keys constant text[] := ARRAY['action','operation','op','opType','subType'];
BEGIN
  IF to_regclass('deploy_templates') IS NULL OR to_regclass('deploy_template_versions') IS NULL THEN
    RETURN;
  END IF;

  FOR rec IN
    SELECT 'T'::text AS src, t.family AS fam, t.id AS row_id, -1::integer AS ver_idx, t.payload->'steps' AS steps_arr
    FROM deploy_templates t
    WHERE t.family IN ('dp_appmodel_t', 'dp_component_t', 'ops_component_template_t')
      AND jsonb_typeof(t.payload) = 'object'
      AND jsonb_typeof(t.payload->'steps') = 'array'
      AND (t.family = 'dp_appmodel_t' OR NOT (t.payload ? 'content'))
      AND (t.payload::text LIKE '%fileOps%' OR t.payload::text LIKE '%userOps%')
    UNION ALL
    SELECT 'V'::text AS src, ''::text AS fam, vdoc.id AS row_id, (ver.ord - 1)::integer AS ver_idx, ver.doc->'steps' AS steps_arr
    FROM deploy_template_versions vdoc
    CROSS JOIN LATERAL jsonb_array_elements(
      CASE WHEN jsonb_typeof(vdoc.payload->'versions') = 'array' THEN vdoc.payload->'versions' ELSE '[]'::jsonb END
    ) WITH ORDINALITY AS ver(doc, ord)
    WHERE jsonb_typeof(vdoc.payload) = 'object'
      AND jsonb_typeof(ver.doc) = 'object'
      AND jsonb_typeof(ver.doc->'steps') = 'array'
      AND (ver.doc::text LIKE '%fileOps%' OR ver.doc::text LIKE '%userOps%')
  LOOP
    new_steps := '[]'::jsonb;
    steps_changed := false;

    FOR step_idx IN 0 .. jsonb_array_length(rec.steps_arr) - 1 LOOP
      st := rec.steps_arr->step_idx;
      new_st := st;
      valid_step := true;

      IF jsonb_typeof(st) <> 'object' THEN
        new_steps := new_steps || jsonb_build_array(st);
        CONTINUE;
      END IF;

      has_step_type := st ? 'stepType';
      meta := '{}'::jsonb;
      attrs := '{}'::jsonb;

      IF has_step_type THEN
        IF st ?| ARRAY['type','config','name'] OR jsonb_typeof(st->'stepType') <> 'string' THEN
          valid_step := false;
        ELSE
          raw_kind := btrim(st->>'stepType');
          IF raw_kind NOT IN ('fileOps', 'userOps') THEN
            valid_step := false;
          ELSE
            FOR k, v IN SELECT key, value FROM jsonb_each(st) LOOP
              IF k = 'stepType' THEN
                CONTINUE;
              ELSIF k = ANY(c_meta_flat) THEN
                meta := meta || jsonb_build_object(k, v);
              ELSE
                attrs := attrs || jsonb_build_object(k, v);
              END IF;
            END LOOP;
          END IF;
        END IF;
      ELSE
        IF NOT (st ? 'type') OR jsonb_typeof(st->'type') <> 'string' THEN
          valid_step := false;
        ELSE
          raw_kind := btrim(st->>'type');
          IF raw_kind NOT IN ('fileOps', 'userOps') THEN
            valid_step := false;
          ELSIF NOT (st ? 'config') OR jsonb_typeof(st->'config') <> 'object' THEN
            valid_step := false;
          ELSE
            FOR k, v IN SELECT key, value FROM jsonb_each(st) LOOP
              IF NOT (k = ANY(c_outer_nested)) THEN
                valid_step := false;
                EXIT;
              END IF;
              IF k NOT IN ('type', 'config') THEN
                meta := meta || jsonb_build_object(k, v);
              END IF;
            END LOOP;
            attrs := st->'config';
          END IF;
        END IF;
      END IF;

      -- 拦截自定义执行字段与保留字段
      IF valid_step THEN
        FOR k IN SELECT jsonb_object_keys(attrs) LOOP
          IF lower(k) = ANY(c_forbidden_lower) THEN
            valid_step := false;
            EXIT;
          END IF;
        END LOOP;
      END IF;

      -- 提取并校验公共主机与执行账号属性（拒绝别名冲突，绝不擅填账号）
      v_hosts := NULL;
      v_exec_user := NULL;
      IF valid_step THEN
        IF (attrs ? 'hosts') AND (attrs ? 'hostInfos') THEN
          valid_step := false;
        ELSIF attrs ? 'hosts' THEN
          v_hosts := attrs->'hosts';
          attrs := attrs - 'hosts';
        ELSIF attrs ? 'hostInfos' THEN
          v_hosts := attrs->'hostInfos';
          attrs := attrs - 'hostInfos';
        END IF;
        IF valid_step AND v_hosts IS NOT NULL THEN
          IF jsonb_typeof(v_hosts) NOT IN ('string', 'array') THEN
            valid_step := false;
          ELSIF jsonb_typeof(v_hosts) = 'array' THEN
            FOR v IN SELECT value FROM jsonb_array_elements(v_hosts) LOOP
              IF jsonb_typeof(v) NOT IN ('string', 'object') THEN
                valid_step := false;
                EXIT;
              END IF;
            END LOOP;
          END IF;
        END IF;
      END IF;

      IF valid_step THEN
        IF (attrs ? 'execUser') AND (attrs ? 'executeUser') THEN
          valid_step := false;
        ELSIF attrs ? 'execUser' THEN
          v_exec_user := attrs->'execUser';
          attrs := attrs - 'execUser';
        ELSIF attrs ? 'executeUser' THEN
          v_exec_user := attrs->'executeUser';
          attrs := attrs - 'executeUser';
        END IF;
        IF valid_step AND v_exec_user IS NOT NULL AND jsonb_typeof(v_exec_user) <> 'string' THEN
          valid_step := false;
        END IF;
      END IF;

      -- 提取至多一个子操作鉴别键（多键冲突直接保留原值）
      disc_key := NULL;
      disc_count := 0;
      disc_val := NULL;
      IF valid_step THEN
        FOREACH k IN ARRAY c_disc_keys LOOP
          IF attrs ? k THEN
            disc_count := disc_count + 1;
            disc_key := k;
          END IF;
        END LOOP;
        IF disc_count > 1 THEN
          valid_step := false;
        ELSIF disc_count = 1 THEN
          IF jsonb_typeof(attrs->disc_key) <> 'string' OR btrim(attrs->>disc_key) = '' THEN
            valid_step := false;
          ELSE
            disc_val := lower(btrim(attrs->>disc_key));
            attrs := attrs - disc_key;
          END IF;
        END IF;
      END IF;

      target_type := NULL;
      new_attrs := '{}'::jsonb;

      IF valid_step AND raw_kind = 'fileOps' THEN
        -- 1. 显式子操作鉴别
        IF disc_val IS NOT NULL THEN
          CASE disc_val
            WHEN 'copyfile', 'copy' THEN target_type := 'copyFile';
            WHEN 'deletefile', 'delete', 'remove' THEN target_type := 'deleteFile';
            WHEN 'sedprofile', 'sed', 'replace' THEN target_type := 'sedProfile';
            WHEN 'uncompress', 'unzip', 'extract', 'untar' THEN target_type := 'uncompress';
            WHEN 'updatepermissions', 'chmod', 'chown', 'permissions' THEN target_type := 'updatePermissions';
            ELSE valid_step := false;
          END CASE;
        END IF;

        -- 2. 提取文件参数行（拒绝 fileParams 与顶层行属性混用）
        IF valid_step THEN
          IF attrs ? 'fileParams' THEN
            IF (attrs - 'fileParams') <> '{}'::jsonb
               OR jsonb_typeof(attrs->'fileParams') <> 'array'
               OR jsonb_array_length(attrs->'fileParams') < 1
               OR jsonb_array_length(attrs->'fileParams') > 100 THEN
              valid_step := false;
            ELSE
              raw_rows := attrs->'fileParams';
            END IF;
          ELSE
            IF attrs = '{}'::jsonb THEN
              valid_step := false;
            ELSE
              raw_rows := jsonb_build_array(attrs);
            END IF;
          END IF;
        END IF;

        -- 3. 无鉴别键时仅接受绝对互斥、无歧义的字段签名
        IF valid_step AND target_type IS NULL THEN
          FOR row_idx IN 0 .. jsonb_array_length(raw_rows) - 1 LOOP
            row_obj := raw_rows->row_idx;
            IF jsonb_typeof(row_obj) <> 'object' OR row_obj = '{}'::jsonb THEN
              valid_step := false;
              EXIT;
            END IF;
            row_inferred := NULL;
            IF row_obj ?| ARRAY['oldStr','sourceContent','key','newStr','targetContent','value','profilePath'] THEN
              row_inferred := 'sedProfile';
            ELSIF row_obj ?| ARRAY['mode','permissions','authority','owner','user','group'] THEN
              row_inferred := 'updatePermissions';
            ELSIF row_obj ? 'uncompressDir' THEN
              row_inferred := 'uncompress';
            ELSIF row_obj ? 'dstPath' THEN
              row_inferred := 'copyFile';
            ELSE
              -- 如仅有 filePath 或 sourcePath+targetPath / filePath+destPath 等存在多义解释，显式拒绝
              valid_step := false;
              EXIT;
            END IF;
            IF target_type IS NULL THEN
              target_type := row_inferred;
            ELSIF target_type <> row_inferred THEN
              valid_step := false;
              EXIT;
            END IF;
          END LOOP;
        END IF;

        -- 4. 逐行严格校验字段集合、类型与别名冲突，并规范化为 5.15 字段名
        IF valid_step AND target_type IS NOT NULL THEN
          norm_rows := '[]'::jsonb;
          FOR row_idx IN 0 .. jsonb_array_length(raw_rows) - 1 LOOP
            row_obj := raw_rows->row_idx;
            IF jsonb_typeof(row_obj) <> 'object' THEN
              valid_step := false;
              EXIT;
            END IF;
            FOR k, v IN SELECT key, value FROM jsonb_each(row_obj) LOOP
              IF jsonb_typeof(v) <> 'string' THEN
                valid_step := false;
                EXIT;
              END IF;
            END LOOP;
            IF NOT valid_step THEN
              EXIT;
            END IF;

            IF target_type = 'copyFile' THEN
              FOR k IN SELECT jsonb_object_keys(row_obj) LOOP
                IF NOT (k = ANY(ARRAY['srcPath','sourcePath','filePath','destPath','targetPath','dstPath'])) THEN
                  valid_step := false;
                  EXIT;
                END IF;
              END LOOP;
              c1 := (CASE WHEN row_obj ? 'srcPath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'sourcePath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'filePath' THEN 1 ELSE 0 END);
              c2 := (CASE WHEN row_obj ? 'destPath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'targetPath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'dstPath' THEN 1 ELSE 0 END);
              v1 := COALESCE(row_obj->>'srcPath', row_obj->>'sourcePath', row_obj->>'filePath');
              v2 := COALESCE(row_obj->>'destPath', row_obj->>'targetPath', row_obj->>'dstPath');
              IF NOT valid_step OR c1 <> 1 OR c2 <> 1 OR btrim(v1) = '' OR btrim(v2) = '' THEN
                valid_step := false;
                EXIT;
              END IF;
              norm_row := jsonb_build_object('srcPath', v1, 'destPath', v2);

            ELSIF target_type = 'deleteFile' THEN
              FOR k IN SELECT jsonb_object_keys(row_obj) LOOP
                IF NOT (k = ANY(ARRAY['filePath','targetPath','destPath'])) THEN
                  valid_step := false;
                  EXIT;
                END IF;
              END LOOP;
              c1 := (CASE WHEN row_obj ? 'filePath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'targetPath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'destPath' THEN 1 ELSE 0 END);
              v1 := COALESCE(row_obj->>'filePath', row_obj->>'targetPath', row_obj->>'destPath');
              IF NOT valid_step OR c1 <> 1 OR btrim(v1) = '' THEN
                valid_step := false;
                EXIT;
              END IF;
              norm_row := jsonb_build_object('filePath', v1);

            ELSIF target_type = 'sedProfile' THEN
              FOR k IN SELECT jsonb_object_keys(row_obj) LOOP
                IF NOT (k = ANY(ARRAY['filePath','targetPath','profilePath','oldStr','sourceContent','key','newStr','targetContent','value'])) THEN
                  valid_step := false;
                  EXIT;
                END IF;
              END LOOP;
              c1 := (CASE WHEN row_obj ? 'filePath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'targetPath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'profilePath' THEN 1 ELSE 0 END);
              c2 := (CASE WHEN row_obj ? 'oldStr' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'sourceContent' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'key' THEN 1 ELSE 0 END);
              c3 := (CASE WHEN row_obj ? 'newStr' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'targetContent' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'value' THEN 1 ELSE 0 END);
              v1 := COALESCE(row_obj->>'filePath', row_obj->>'targetPath', row_obj->>'profilePath');
              v2 := COALESCE(row_obj->>'oldStr', row_obj->>'sourceContent', row_obj->>'key');
              v3 := COALESCE(row_obj->>'newStr', row_obj->>'targetContent', row_obj->>'value');
              IF NOT valid_step OR c1 <> 1 OR c2 <> 1 OR c3 <> 1 OR btrim(v1) = '' OR btrim(v2) = '' THEN
                valid_step := false;
                EXIT;
              END IF;
              norm_row := jsonb_build_object('filePath', v1, 'oldStr', v2, 'newStr', v3);

            ELSIF target_type = 'uncompress' THEN
              FOR k IN SELECT jsonb_object_keys(row_obj) LOOP
                IF NOT (k = ANY(ARRAY['filePath','srcPath','sourcePath','destPath','targetPath','uncompressDir'])) THEN
                  valid_step := false;
                  EXIT;
                END IF;
              END LOOP;
              c1 := (CASE WHEN row_obj ? 'filePath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'srcPath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'sourcePath' THEN 1 ELSE 0 END);
              c2 := (CASE WHEN row_obj ? 'destPath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'targetPath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'uncompressDir' THEN 1 ELSE 0 END);
              v1 := COALESCE(row_obj->>'filePath', row_obj->>'srcPath', row_obj->>'sourcePath');
              v2 := COALESCE(row_obj->>'destPath', row_obj->>'targetPath', row_obj->>'uncompressDir');
              IF NOT valid_step OR c1 <> 1 OR c2 <> 1 OR btrim(v1) = '' OR btrim(v2) = '' THEN
                valid_step := false;
                EXIT;
              END IF;
              norm_row := jsonb_build_object('filePath', v1, 'destPath', v2);

            ELSIF target_type = 'updatePermissions' THEN
              FOR k IN SELECT jsonb_object_keys(row_obj) LOOP
                IF NOT (k = ANY(ARRAY['filePath','targetPath','destPath','mode','permissions','authority','owner','user','group'])) THEN
                  valid_step := false;
                  EXIT;
                END IF;
              END LOOP;
              c1 := (CASE WHEN row_obj ? 'filePath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'targetPath' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'destPath' THEN 1 ELSE 0 END);
              c2 := (CASE WHEN row_obj ? 'mode' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'permissions' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'authority' THEN 1 ELSE 0 END);
              c3 := (CASE WHEN row_obj ? 'owner' THEN 1 ELSE 0 END)
                  + (CASE WHEN row_obj ? 'user' THEN 1 ELSE 0 END);
              v1 := COALESCE(row_obj->>'filePath', row_obj->>'targetPath', row_obj->>'destPath');
              v2 := COALESCE(row_obj->>'mode', row_obj->>'permissions', row_obj->>'authority');
              v3 := COALESCE(row_obj->>'owner', row_obj->>'user');
              IF NOT valid_step OR c1 <> 1 OR c2 > 1 OR c3 > 1 OR btrim(v1) = '' THEN
                valid_step := false;
                EXIT;
              END IF;
              IF row_obj ? 'group' THEN
                v_group := row_obj->>'group';
                IF btrim(v_group) = '' OR v3 IS NULL OR btrim(v3) = '' OR position(':' in v3) > 0 THEN
                  valid_step := false;
                  EXIT;
                END IF;
                v3 := v3 || ':' || v_group;
              END IF;
              IF (v2 IS NULL OR btrim(v2) = '') AND (v3 IS NULL OR btrim(v3) = '') THEN
                valid_step := false;
                EXIT;
              END IF;
              norm_row := jsonb_build_object('filePath', v1);
              IF v2 IS NOT NULL AND btrim(v2) <> '' THEN
                norm_row := norm_row || jsonb_build_object('mode', v2);
              END IF;
              IF v3 IS NOT NULL AND btrim(v3) <> '' THEN
                norm_row := norm_row || jsonb_build_object('owner', v3);
              END IF;
            END IF;

            norm_rows := norm_rows || jsonb_build_array(norm_row);
          END LOOP;

          IF valid_step THEN
            new_attrs := jsonb_build_object('fileParams', norm_rows);
          END IF;
        END IF;

      ELSIF valid_step AND raw_kind = 'userOps' THEN
        -- userOps 必须具备唯一显式子操作鉴别键，防止增删改账号/用户组歧义
        IF disc_val IS NULL THEN
          valid_step := false;
        ELSE
          CASE disc_val
            WHEN 'addgroup', 'creategroup', 'add_group', 'create_group' THEN target_type := 'addGroup';
            WHEN 'delgroup', 'deletegroup', 'removegroup', 'del_group', 'delete_group' THEN target_type := 'delGroup';
            WHEN 'adduser', 'createuser', 'add_user', 'create_user' THEN target_type := 'addUser';
            WHEN 'deluser', 'deleteuser', 'removeuser', 'del_user', 'delete_user' THEN target_type := 'delUser';
            WHEN 'updateuser', 'modifyuser', 'moduser', 'update_user', 'modify_user' THEN target_type := 'updateUser';
            ELSE valid_step := false;
          END CASE;
        END IF;

        IF valid_step AND target_type = 'addGroup' THEN
          FOR k IN SELECT jsonb_object_keys(attrs) LOOP
            IF NOT (k = ANY(ARRAY['groupName','gid'])) THEN
              valid_step := false;
              EXIT;
            END IF;
          END LOOP;
          IF valid_step AND (NOT (attrs ? 'groupName') OR jsonb_typeof(attrs->'groupName') <> 'string' OR btrim(attrs->>'groupName') = '') THEN
            valid_step := false;
          END IF;
          IF valid_step THEN
            new_attrs := jsonb_build_object('groupName', attrs->'groupName');
            IF attrs ? 'gid' THEN
              IF jsonb_typeof(attrs->'gid') = 'string' THEN
                new_attrs := new_attrs || jsonb_build_object('gid', attrs->'gid');
              ELSIF jsonb_typeof(attrs->'gid') = 'number' AND (attrs->>'gid') ~ '^[0-9]{1,5}$' THEN
                new_attrs := new_attrs || jsonb_build_object('gid', to_jsonb(attrs->>'gid'));
              ELSE
                valid_step := false;
              END IF;
            END IF;
          END IF;

        ELSIF valid_step AND target_type = 'delGroup' THEN
          FOR k IN SELECT jsonb_object_keys(attrs) LOOP
            IF k <> 'groupName' THEN
              valid_step := false;
              EXIT;
            END IF;
          END LOOP;
          IF valid_step AND (NOT (attrs ? 'groupName') OR jsonb_typeof(attrs->'groupName') <> 'string' OR btrim(attrs->>'groupName') = '') THEN
            valid_step := false;
          END IF;
          IF valid_step THEN
            new_attrs := jsonb_build_object('groupName', attrs->'groupName');
          END IF;

        ELSIF valid_step AND target_type = 'addUser' THEN
          FOR k IN SELECT jsonb_object_keys(attrs) LOOP
            IF NOT (k = ANY(ARRAY['userName','groupName','password','v1HostCredential'])) THEN
              valid_step := false;
              EXIT;
            END IF;
          END LOOP;
          IF valid_step AND (NOT (attrs ? 'userName') OR jsonb_typeof(attrs->'userName') <> 'string' OR btrim(attrs->>'userName') = '') THEN
            valid_step := false;
          END IF;
          IF valid_step AND (attrs ? 'groupName') AND jsonb_typeof(attrs->'groupName') <> 'string' THEN
            valid_step := false;
          END IF;
          IF valid_step THEN
            c1 := (CASE WHEN attrs ? 'password' THEN 1 ELSE 0 END)
                + (CASE WHEN attrs ? 'v1HostCredential' THEN 1 ELSE 0 END);
            IF c1 <> 1 THEN
              valid_step := false;
            ELSIF attrs ? 'password' AND (jsonb_typeof(attrs->'password') <> 'string' OR btrim(attrs->>'password') = '') THEN
              valid_step := false;
            ELSIF attrs ? 'v1HostCredential' AND (jsonb_typeof(attrs->'v1HostCredential') <> 'string' OR btrim(attrs->>'v1HostCredential') = '') THEN
              valid_step := false;
            END IF;
          END IF;
          IF valid_step THEN
            new_attrs := jsonb_build_object('userName', attrs->'userName');
            IF attrs ? 'groupName' THEN
              new_attrs := new_attrs || jsonb_build_object('groupName', attrs->'groupName');
            END IF;
            IF attrs ? 'password' THEN
              new_attrs := new_attrs || jsonb_build_object('password', attrs->'password');
            ELSIF attrs ? 'v1HostCredential' THEN
              new_attrs := new_attrs || jsonb_build_object('v1HostCredential', attrs->'v1HostCredential');
            END IF;
          END IF;

        ELSIF valid_step AND target_type = 'delUser' THEN
          FOR k IN SELECT jsonb_object_keys(attrs) LOOP
            IF k <> 'userName' THEN
              valid_step := false;
              EXIT;
            END IF;
          END LOOP;
          IF valid_step AND (NOT (attrs ? 'userName') OR jsonb_typeof(attrs->'userName') <> 'string' OR btrim(attrs->>'userName') = '') THEN
            valid_step := false;
          END IF;
          IF valid_step THEN
            new_attrs := jsonb_build_object('userName', attrs->'userName');
          END IF;

        ELSIF valid_step AND target_type = 'updateUser' THEN
          FOR k IN SELECT jsonb_object_keys(attrs) LOOP
            IF NOT (k = ANY(ARRAY['userName','groupName','password','v1HostCredential'])) THEN
              valid_step := false;
              EXIT;
            END IF;
          END LOOP;
          IF valid_step AND (NOT (attrs ? 'userName') OR jsonb_typeof(attrs->'userName') <> 'string' OR btrim(attrs->>'userName') = '') THEN
            valid_step := false;
          END IF;
          IF valid_step AND (attrs ? 'groupName') AND jsonb_typeof(attrs->'groupName') <> 'string' THEN
            valid_step := false;
          END IF;
          IF valid_step THEN
            c1 := (CASE WHEN attrs ? 'password' THEN 1 ELSE 0 END)
                + (CASE WHEN attrs ? 'v1HostCredential' THEN 1 ELSE 0 END);
            IF c1 > 1 THEN
              valid_step := false;
            ELSIF attrs ? 'password' AND (jsonb_typeof(attrs->'password') <> 'string' OR btrim(attrs->>'password') = '') THEN
              valid_step := false;
            ELSIF attrs ? 'v1HostCredential' AND (jsonb_typeof(attrs->'v1HostCredential') <> 'string' OR btrim(attrs->>'v1HostCredential') = '') THEN
              valid_step := false;
            ELSIF c1 = 0 AND (NOT (attrs ? 'groupName') OR btrim(attrs->>'groupName') = '') THEN
              valid_step := false;
            END IF;
          END IF;
          IF valid_step THEN
            new_attrs := jsonb_build_object('userName', attrs->'userName');
            IF attrs ? 'groupName' THEN
              new_attrs := new_attrs || jsonb_build_object('groupName', attrs->'groupName');
            END IF;
            IF attrs ? 'password' THEN
              new_attrs := new_attrs || jsonb_build_object('password', attrs->'password');
            ELSIF attrs ? 'v1HostCredential' THEN
              new_attrs := new_attrs || jsonb_build_object('v1HostCredential', attrs->'v1HostCredential');
            END IF;
          END IF;
        END IF;
      END IF;

      IF valid_step AND target_type IS NOT NULL THEN
        IF v_hosts IS NOT NULL THEN
          new_attrs := new_attrs || jsonb_build_object('hosts', v_hosts);
        END IF;
        IF v_exec_user IS NOT NULL THEN
          new_attrs := new_attrs || jsonb_build_object('execUser', v_exec_user);
        END IF;
        IF has_step_type THEN
          new_st := meta || jsonb_build_object('stepType', target_type) || new_attrs;
        ELSE
          new_st := meta || jsonb_build_object('type', target_type, 'config', new_attrs);
        END IF;
        IF new_st IS DISTINCT FROM st THEN
          steps_changed := true;
        END IF;
      END IF;

      new_steps := new_steps || jsonb_build_array(new_st);
    END LOOP;

    IF steps_changed THEN
      IF rec.src = 'T' THEN
        UPDATE deploy_templates
        SET payload = jsonb_set(payload, '{steps}', new_steps, false)
        WHERE family = rec.fam
          AND id = rec.row_id
          AND payload->'steps' IS DISTINCT FROM new_steps;
      ELSE
        UPDATE deploy_template_versions
        SET payload = jsonb_set(payload, ARRAY['versions', rec.ver_idx::text, 'steps'], new_steps, false)
        WHERE id = rec.row_id
          AND payload->'versions'->rec.ver_idx->'steps' IS DISTINCT FROM new_steps;
      END IF;
    END IF;
  END LOOP;
END $v187$;
`
