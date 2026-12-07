-- An independent instance cannot determine which target changes reached the
-- original hosts. Preserve historical evidence and stop copied dispatches.
DO $restore_foundation$
DECLARE
    space text;
    restored_at timestamptz := clock_timestamp();
BEGIN
    -- Older archives may predate the per-environment catalog and v94 tables.
    IF to_regclass('public.liveops_environment_storage') IS NULL THEN
        RETURN;
    END IF;
    FOR space IN
        SELECT n.nspname
        FROM pg_namespace n JOIN pg_class c ON c.relnamespace=n.oid
        WHERE c.relname='liveops_basic_salt_targets' AND c.relkind='r'
          AND (n.nspname='public' OR n.nspname IN (SELECT namespace FROM public.liveops_environment_storage))
    LOOP
        EXECUTE format($children$
            UPDATE %1$I.liveops_salt_file_targets t
            SET state=CASE WHEN t.state='ready' AND t.upstream_jid IS NULL THEN 'failed' ELSE 'unknown' END,
                reason=CASE WHEN t.state='ready' AND t.upstream_jid IS NULL
                       THEN '独立恢复时原文件尚未下发'
                       ELSE '独立恢复时原文件可能已下发，结果待核对' END,
                claim_id=NULL,updated_at=$1
            FROM %1$I.liveops_basic_salt_targets p
            JOIN %1$I.liveops_salt_file_jobs j ON j.id=p.salt_job AND j.app_id=p.app_id
            WHERE t.job=j.id AND t.state IN ('ready','submitting','accepted','checking')
        $children$,space) USING restored_at;

        EXECUTE format($versions$
            UPDATE %1$I.liveops_salt_file_backups b
            SET state='unknown',updated_at=$1
            FROM %1$I.liveops_basic_salt_targets p
            WHERE (b.app_id,b.asset_id,b.original_path,b.version_path,b.grant_id,b.master_revision,b.rule_version)
                 =(p.app_id,p.asset_id,p.destination,p.backup_path,p.grant_id,p.master_revision,p.rule_version)
              AND b.state='copying'
        $versions$,space) USING restored_at;

        EXECUTE format($parents$
            WITH foundation_jobs AS (
                SELECT DISTINCT t.job FROM %1$I.liveops_basic_salt_targets p
                JOIN %1$I.liveops_basic_targets t ON t.id=p.target AND t.transport='salt'
                JOIN %1$I.liveops_basic_jobs j ON j.job=t.job AND j.kind='sendfile'
                JOIN %1$I.ops_job_t o ON o.job_oid=t.job AND o.appid=p.app_id
            ), pending AS (
                SELECT t.id,p.salt_job,p.phase,
                    (t.status='running' OR t.lease_hash IS NOT NULL OR p.claim_id IS NOT NULL
                     OR p.salt_job IS NOT NULL OR coalesce(p.phase<>'queued',false)) AS possibly_executed
                FROM %1$I.liveops_basic_targets t JOIN foundation_jobs j ON j.job=t.job
                LEFT JOIN %1$I.liveops_basic_salt_targets p ON p.target=t.id
                WHERE t.status IN ('queued','running')
            ), stopped AS (
                UPDATE %1$I.liveops_basic_targets t
                SET status=CASE WHEN p.possibly_executed THEN 'fail' ELSE 'canceled' END,
                    lease_hash=NULL,finished_at=$1,
                    receipt=coalesce(t.receipt,'{}') || jsonb_build_object('success',false,
                        'state',CASE WHEN p.possibly_executed THEN 'unknown' ELSE 'canceled' END,
                        'message',CASE WHEN p.phase='attributes' THEN '独立恢复时文件内容已核对，属性结果待核对'
                                       WHEN p.possibly_executed THEN '独立恢复时原作业可能已执行，结果待核对'
                                       ELSE '独立恢复时原作业尚未领取，未执行' END)
                FROM pending p WHERE t.id=p.id
                RETURNING t.id,t.job,t.task,t.node_name,t.receipt,p.salt_job
            ), finished_phases AS (
                UPDATE %1$I.liveops_basic_salt_targets p
                SET phase='finished',claim_id=NULL,claim_until=NULL
                FROM stopped s WHERE p.target=s.id
            ), stopped_jobs AS (
                SELECT DISTINCT job FROM stopped
            ), finished_tasks AS (
                UPDATE %1$I.ops_task_t t SET status='fail'
                WHERE EXISTS (SELECT 1 FROM stopped s WHERE t.id=s.task AND t.job_oid=s.job)
                   OR (t.task_type='end' AND EXISTS (SELECT 1 FROM stopped_jobs s WHERE t.job_oid=s.job))
            ), finished_jobs AS (
                UPDATE %1$I.ops_job_t o SET status='fail',last_updated_date=$1
                FROM stopped_jobs s WHERE o.job_oid=s.job
                RETURNING o.job_oid,o.created_by
            ), released_payloads AS (
                UPDATE %1$I.liveops_basic_jobs j SET payload=NULL
                FROM stopped_jobs s WHERE j.job=s.job
            ), task_logs AS (
                INSERT INTO %1$I.ops_task_log_t(task_oid,type,source,status,server_name,salt_job_oid,executed_result,created_date)
                SELECT task,'restore','独立恢复','fail',node_name,salt_job,
                    jsonb_build_array(receipt || jsonb_build_object('time',to_char($1,'YYYY-MM-DD HH24:MI:SS'),'logtype','fail'))::text,$1
                FROM stopped
            )
            INSERT INTO %1$I.ops_job_log_t AS existing(id,job_oid,running_log,created_date,created_by)
            SELECT job_oid,job_oid,jsonb_build_array(jsonb_build_object('taskType','end','time',to_char($1,'YYYY-MM-DD HH24:MI:SS'),
                'message','独立恢复已终止未完成的文件分发目标'))::text,$1,created_by FROM finished_jobs
            ON CONFLICT (id) DO UPDATE
            SET running_log=(coalesce(nullif(existing.running_log,'')::jsonb,'[]') || excluded.running_log::jsonb)::text
            WHERE existing.job_oid=excluded.job_oid
        $parents$,space) USING restored_at;

        IF to_regclass(format('%I.liveops_basic_salt_ops',space)) IS NOT NULL THEN
            EXECUTE format($ops$
                WITH op_jobs AS (
                    SELECT DISTINCT t.job FROM %1$I.liveops_basic_salt_ops p
                    JOIN %1$I.liveops_basic_targets t ON t.id=p.target AND t.transport='salt'
                    JOIN %1$I.liveops_basic_jobs j ON j.job=t.job AND j.kind IN ('runscript','pushfile')
                    JOIN %1$I.ops_job_t o ON o.job_oid=t.job AND o.appid=p.app_id
                ), pending AS (
                    SELECT t.id,p.salt_jid,
                        (t.status='running' OR p.claim_id IS NOT NULL OR p.salt_jid IS NOT NULL OR coalesce(p.phase<>'queued',false)) AS possibly_executed
                    FROM %1$I.liveops_basic_targets t JOIN op_jobs j ON j.job=t.job
                    LEFT JOIN %1$I.liveops_basic_salt_ops p ON p.target=t.id
                    WHERE t.status IN ('queued','running')
                ), stopped AS (
                    UPDATE %1$I.liveops_basic_targets t
                    SET status=CASE WHEN p.possibly_executed THEN 'fail' ELSE 'canceled' END,
                        lease_hash=NULL,finished_at=$1,
                        receipt=coalesce(t.receipt,'{}') || jsonb_build_object('success',false,
                            'state',CASE WHEN p.possibly_executed THEN 'unknown' ELSE 'canceled' END,
                            'message',CASE WHEN p.possibly_executed THEN '独立恢复时原 Salt 作业可能已执行，结果待核对'
                                           ELSE '独立恢复时原 Salt 作业尚未领取，未执行' END)
                    FROM pending p WHERE t.id=p.id
                    RETURNING t.id,t.job,t.task,t.node_name,t.receipt,p.salt_jid
                ), finished_phases AS (
                    UPDATE %1$I.liveops_basic_salt_ops p
                    SET phase='finished',claim_id=NULL,claim_until=NULL
                    FROM stopped s WHERE p.target=s.id
                ), stopped_jobs AS (
                    SELECT DISTINCT job FROM stopped
                ), finished_tasks AS (
                    UPDATE %1$I.ops_task_t t SET status='fail'
                    WHERE EXISTS (SELECT 1 FROM stopped s WHERE t.id=s.task AND t.job_oid=s.job)
                       OR (t.task_type='end' AND EXISTS (SELECT 1 FROM stopped_jobs s WHERE t.job_oid=s.job))
                ), finished_jobs AS (
                    UPDATE %1$I.ops_job_t o SET status='fail',last_updated_date=$1
                    FROM stopped_jobs s WHERE o.job_oid=s.job
                    RETURNING o.job_oid,o.created_by
                )
                INSERT INTO %1$I.ops_task_log_t(task_oid,type,source,status,server_name,salt_job_oid,executed_result,created_date)
                SELECT task,'restore','独立恢复','fail',node_name,salt_jid,
                    jsonb_build_array(receipt || jsonb_build_object('time',to_char($1,'YYYY-MM-DD HH24:MI:SS'),'logtype','fail'))::text,$1
                FROM stopped
            $ops$,space) USING restored_at;
        END IF;

        IF to_regclass(format('%I.liveops_salt_op_targets',space)) IS NOT NULL THEN
            EXECUTE format($saltops$
                UPDATE %1$I.liveops_salt_op_targets
                SET state=CASE WHEN state='ready' AND salt_jid IS NULL THEN 'failed' ELSE 'unknown' END,
                    reason=CASE WHEN state='ready' AND salt_jid IS NULL
                           THEN '独立恢复时原 Salt 作业尚未下发'
                           ELSE '独立恢复时原 Salt 作业可能已下发，结果待核对' END,
                    claim_id=NULL,updated_at=$1
                WHERE state IN ('ready','submitting','accepted')
            $saltops$,space) USING restored_at;
        END IF;
    END LOOP;
END
$restore_foundation$;
