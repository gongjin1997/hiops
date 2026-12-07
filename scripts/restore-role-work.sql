-- The backup may contain a command still in transit to the original host.
-- A separately restored instance must never dispatch that command again.
DO $restore_roles$
DECLARE
    job record;
    space text;
    detail text;
BEGIN
    FOR job IN
        SELECT id, project_id, action, status, actor, role, lifecycle_log_id, lifecycle_binding
        FROM public.relay_node_agent_installs
        WHERE action IN ('start','stop') AND status IN ('queued','leased')
        FOR UPDATE
    LOOP
        detail := CASE job.status WHEN 'queued' THEN '独立恢复时原角色作业尚未领取'
                                 ELSE '独立恢复时原角色操作已领取，结果待核对' END;
        UPDATE public.relay_node_agent_installs
        SET status=CASE job.status WHEN 'queued' THEN 'expired' ELSE 'unknown' END,
            finished_at=clock_timestamp(), lease_hash=NULL, lease_until=NULL, lifecycle_message=detail
        WHERE id=job.id;
        SELECT coalesce((SELECT namespace FROM public.liveops_environment_storage WHERE environment_id=job.project_id),'public') INTO space;
        EXECUTE format('UPDATE %I.ap_operate_log_t SET operate_result=''fail'',operate_log=$1,last_updated_date=clock_timestamp()
            WHERE id=$2 AND app_id=$3 AND target_type=$4 AND target_id=$5 AND created_by=$6 AND operate_type=$7
                AND split_part(operate_log,'' '',1)=$8',space)
            USING job.id||' '||detail,job.lifecycle_log_id,job.lifecycle_binding->>'application',job.role,
                  (job.lifecycle_binding->>'directoryId')::integer,job.actor,job.action,job.id;
    END LOOP;
    IF to_regclass('public.relay_legacy_agent_maintenance') IS NOT NULL THEN
        FOR job IN
            SELECT q.id,q.project_id,q.action,q.status,q.actor,q.node_name,q.node_address,
                   b.app_id,b.directory_id,b.log_id
            FROM public.relay_node_agent_installs q
            JOIN public.relay_legacy_agent_maintenance b
              ON b.job_id=q.id AND b.project_id=q.project_id AND b.actor=q.actor
            WHERE q.role='agent' AND q.action IN ('install','upgrade','uninstall')
              AND q.status IN ('queued','leased')
            FOR UPDATE OF q,b
        LOOP
            detail := CASE job.status WHEN 'queued' THEN 'expired' ELSE 'unknown' END;
            UPDATE public.relay_node_agent_installs
            SET status=detail,finished_at=clock_timestamp(),lease_hash=NULL,lease_until=NULL
            WHERE id=job.id;
            SELECT coalesce((SELECT namespace FROM public.liveops_environment_storage WHERE environment_id=job.project_id),'public') INTO space;
            EXECUTE format('UPDATE %I.ap_operate_log_t
                SET operate_result=$1,last_updated_by=$2,last_updated_date=clock_timestamp()
                WHERE id=$3 AND app_id=$4 AND target_type=''agent'' AND target_id=$5 AND created_by=$2
                  AND operate_type=$6 AND operate_log=$7 AND host_name=$8 AND host_ip=$9', space)
                USING detail,job.actor,job.log_id,job.app_id,job.directory_id,job.action,
                      'agent-maintenance:'||job.id,job.node_name,job.node_address;
        END LOOP;
    END IF;
    FOR space IN
        SELECT n.nspname FROM pg_namespace n JOIN pg_class c ON c.relnamespace=n.oid
        WHERE c.relname='liveops_role_runtime' AND c.relkind='r' AND
            (n.nspname='public' OR n.nspname IN (SELECT namespace FROM public.liveops_environment_storage))
    LOOP
        EXECUTE format('WITH interrupted AS (
            UPDATE %I.liveops_role_runtime SET outcome=''unknown'',due=clock_timestamp()
            WHERE outcome=''dispatched'' RETURNING log_id,app_id,request_id)
            UPDATE %I.ap_operate_log_t l SET operate_result=''unknown'',
                operate_log=i.request_id||'' 独立恢复时旧站点操作已发出，结果待核对'',last_updated_date=clock_timestamp()
            FROM interrupted i WHERE l.id=i.log_id AND l.app_id=i.app_id',space,space);
    END LOOP;
END
$restore_roles$;

