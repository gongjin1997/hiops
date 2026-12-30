// Package binding 核对部署记录与执行的归属。查询事务须已进入对应环境。
package binding

// RunJoin 核对堆栈 d 和执行 r 的来源、版本及发起人。环境由请求限定。
const RunJoin = `r.id=d.execution_run_id AND r.kind='template' AND r.actor=d.created_by
 AND r.source_ref=d.template_id||d.run_group_id
 AND r.inputs_json=CASE WHEN d.run_group_id=''
   THEN jsonb_build_object('templateId',d.template_id,'templateVersion',d.template_version,'templateRevision',d.template_revision)
   ELSE jsonb_build_object('runGroupId',d.run_group_id,'runGroupVersion',d.run_group_version,'members',d.members) END`
