// Package precheck shares the project selection rule between the delivery list and the overview.
package precheck

// CoveredProjects is the FROM and WHERE clause for projects p whose newest
// covering precheck is latest. An empty service list checks the whole version.
// Callers decide separately whether sealed projects can be selected.
const CoveredProjects = `
 FROM delivery_v2_projects p
 CROSS JOIN LATERAL (
  SELECT coalesce(jsonb_agg(DISTINCT i.service_name), to_jsonb(p.selected_services)) AS services
  FROM delivery_v2_plan_items i
  WHERE i.environment_id=p.environment_id AND i.project_id=p.id
    AND i.to_version_id=latest.version_id AND i.action NOT IN ('skip','check')
 ) need
 WHERE p.environment_id=latest.environment_id AND p.product=latest.product
 AND latest.version_id<>'' AND p.target_version_id=latest.version_id
 AND p.scenario NOT IN ('dialingTest','rollback')
 AND (
  latest.services='[]'::jsonb
  OR (need.services<>'[]'::jsonb AND latest.services @> need.services)
 )
 AND NOT EXISTS (
  SELECT 1 FROM delivery_precheck_runs n
  WHERE n.environment_id=latest.environment_id AND n.version_id=latest.version_id
    AND (n.created_at,n.id)>(latest.created_at,latest.id)
    AND (
     CASE WHEN jsonb_typeof(n.services)='array' THEN jsonb_array_length(n.services) ELSE 0 END = 0
     OR (need.services<>'[]'::jsonb AND jsonb_typeof(n.services)='array' AND n.services @> need.services)
    )
 )`
