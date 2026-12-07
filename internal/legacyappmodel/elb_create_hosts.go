package legacyappmodel

import (
	"context"
	"database/sql"
	"maps"
	"net/netip"
	"strings"

	"github.com/lib/pq"
)

// Stored in the sealed runtime work alongside the resolved request. Preserve
// the original lookup so a newly ambiguous name also invalidates a write.
type elbCreateHostBinding struct {
	LookupTaskID string              `json:"lookupTaskId,omitempty"`
	TaskID       string              `json:"taskId"`
	InstanceID   string              `json:"instanceId"`
	Backend      ELBCreateBackend    `json:"backend"`
	Scope        ELBCreateCloudScope `json:"scope"`
}

func (s service) resolveELBCreateStep(ctx context.Context, tx *sql.Tx, app string, job, run document, work runtimeWork, spec document) (ELBCreateCloudScope, ELBCreateInput, []elbCreateHostBinding, error) {
	var scope ELBCreateCloudScope
	var input ELBCreateInput
	if app == "" || work.appID != app || job.string("appId") != app || run != nil && run.string("appId") != app {
		return scope, input, nil, errELBCreateScope
	}
	if err := validateELBCreateStep(spec); err != nil {
		return scope, input, nil, err
	}
	input.OutParam = spec.string("outParam")
	tokens := elbHostToken.FindAllStringSubmatch(spec.string("relatedEc2"), -1)
	if len(tokens) > 256 {
		return scope, input, nil, errELBCreateInput
	}
	expressions := make([]string, 0, len(tokens))
	for _, token := range tokens {
		expressions = append(expressions, "${"+token[1]+"}")
	}
	rows, _ := elbCreateListenerRows(spec["listeners"])
	resolved := make([]document, len(rows))
	var fields []resourceField
	for i, listener := range rows {
		resolved[i] = maps.Clone(listener)
		for _, key := range []string{"name", "listenerPort", "protocol", "timeOut", "backendPort", "algorithm", "sessionStickyType",
			"healthCheckType", "healthCheckTimeOut", "healthCheckDelay", "healthCheckMaxRetries", "healthCheckUrl", "healthCheckPort"} {
			if value, ok := listener[key].(string); ok && strings.Contains(value, "${") {
				expressions = append(expressions, value)
				fields = append(fields, resourceField{resolved[i], key})
			}
		}
	}
	values, err := s.loadDeploymentFields(ctx, tx, app, job, run, work.inputs, expressions)
	if err != nil {
		return scope, input, nil, err
	}
	for _, field := range fields {
		text, err := values.text(field.object.string(field.key), maxCSBStackBody)
		if err != nil {
			return scope, input, nil, err
		}
		if strings.Contains(text, "${") {
			return scope, input, nil, errELBCreateInput
		}
		field.object[field.key] = text
	}
	input.Listeners, err = parseELBCreateListeners(resolved)
	if err != nil {
		return scope, input, nil, err
	}
	hosts, err := values.elbCreateHosts(tokens)
	if err != nil {
		return scope, input, nil, err
	}
	lookups := make([]elbCreateHostLookup, 0, len(hosts))
	positions := make([]int, 0, len(hosts))
	for i, host := range hosts {
		if i == 0 || host.taskID != "" || host.instanceID != "" || host.backend.IP == "" {
			lookups = append(lookups, elbCreateHostLookup{host.backend.HostName, host.taskID})
			positions = append(positions, i)
		}
		input.Backends = append(input.Backends, host.backend)
	}
	bindings, err := readELBCreateHosts(ctx, tx, app, lookups)
	if err != nil {
		return scope, input, nil, err
	}
	scope = bindings[0].Scope
	for n, binding := range bindings {
		i := positions[n]
		host := hosts[i]
		if scope != binding.Scope || host.backend.IP != "" && host.backend.IP != binding.Backend.IP ||
			host.instanceID != "" && host.instanceID != binding.InstanceID {
			return scope, input, nil, errELBCreateScope
		}
		input.Backends[i] = binding.Backend
	}
	return scope, input, bindings, nil
}

type elbCreateHost struct {
	backend            ELBCreateBackend
	taskID, instanceID string
}

func (v deploymentFieldValues) elbCreateHosts(tokens [][]string) ([]elbCreateHost, error) {
	var hosts []elbCreateHost
	seen := map[string]elbCreateHost{}
	for _, token := range tokens {
		group, err := v.resourceHostGroup(token)
		if err != nil {
			return nil, err
		}
		for _, row := range group {
			host := elbCreateHost{ELBCreateBackend{HostName: row.string("hostName"), IP: row.string("ip")}, row.string("ec2TaskId"), row.string("instanceId")}
			if !cloudELBName.MatchString(host.backend.HostName) || host.taskID != "" && !validHistoricalEC2ID(host.taskID) ||
				host.instanceID != "" && !validHistoricalEC2ID(host.instanceID) {
				return nil, errELBCreateInput
			}
			for _, field := range []string{"hostName", "ip", "ec2TaskId", "instanceId"} {
				if raw := row[field]; raw != nil {
					if _, ok := raw.(string); !ok {
						return nil, errELBCreateInput
					}
				}
			}
			if host.backend.IP != "" {
				addr, ok := elbCreateBackendAddress(host.backend.IP)
				if !ok {
					return nil, errELBCreateInput
				}
				host.backend.IP = addr
			}
			if previous, found := seen[host.backend.HostName]; found {
				if previous != host {
					return nil, errELBCreateScope
				}
				continue
			}
			if len(hosts) == 128 {
				return nil, errELBCreateInput
			}
			seen[host.backend.HostName] = host
			hosts = append(hosts, host)
		}
	}
	if len(hosts) == 0 {
		return nil, errELBCreateInput
	}
	return hosts, nil
}

func elbCreateBackendAddress(value string) (string, bool) {
	addr, err := netip.ParseAddr(value)
	if err != nil || addr.Zone() != "" || addr.Is4In6() || !addr.IsGlobalUnicast() {
		return "", false
	}
	return addr.String(), true
}

type elbCreateHostLookup struct {
	hostName, taskID string
}

func readELBCreateHosts(ctx context.Context, tx *sql.Tx, app string, lookups []elbCreateHostLookup) ([]elbCreateHostBinding, error) {
	if app == "" || len(lookups) == 0 || len(lookups) > 128 {
		return nil, errELBCreateScope
	}
	names, ids := make([]string, len(lookups)), make([]string, len(lookups))
	byName := false
	for i, lookup := range lookups {
		names[i], ids[i] = lookup.hostName, lookup.taskID
		byName = byName || lookup.taskID == ""
	}
	// Lock matching receipt documents in task ID order, even when the caller
	// selects hosts in another order. Count matches per lookup after locking.
	// Imported records retain a local appId distinct from the cloud appid.
	rows, err := tx.QueryContext(ctx, `
WITH matches AS (
 SELECT request.ordinal, d.id AS task_id,
        coalesce(instance->>'id','') AS instance_id, coalesce(instance->>'ip_address','') AS ip,
        coalesce(payload->>'appid','') AS cloud_app, coalesce(payload->>'projectId','') AS project,
        coalesce(payload->>'account','') AS account, coalesce(payload->>'accountName','') AS account_name,
        coalesce(payload->>'region','') AS region, coalesce(payload->>'securityArea','') AS area
 FROM liveops_deployment_doc d
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(payload->'ec2List')='array' THEN payload->'ec2List' ELSE '[]'::jsonb END) AS instance
 JOIN unnest($3::text[], $4::text[]) WITH ORDINALITY AS request(host_name, task_id, ordinal)
   ON request.host_name=instance->>'host_name' AND (request.task_id='' OR request.task_id=d.id)
 WHERE d.family=$1 AND payload->>'appId'=$2 AND ($5 OR d.id=ANY($4::text[]))
   AND coalesce(nullif(payload->>'id',''),d.id)=d.id
   AND (instance->>'providerPhase'='ready' OR
        (coalesce(instance->>'providerPhase','')='' AND
         ((lower(payload->>'status') IN ('success','running') AND lower(instance->>'status') IN ('active','running','success')) OR
          (lower(payload->>'status')='success' AND coalesce(instance->>'status','')=''))))
 ORDER BY d.id FOR SHARE OF d
), counted AS (
 SELECT matches.*, count(*) OVER (PARTITION BY ordinal) AS match_count FROM matches
)
SELECT ordinal, task_id, instance_id, ip, cloud_app, project, account, account_name, region, area
FROM counted WHERE match_count=1 ORDER BY ordinal`, ec2TaskFamily, app, pq.Array(names), pq.Array(ids), byName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bindings := make([]elbCreateHostBinding, 0, len(lookups))
	for rows.Next() {
		var ordinal int
		var binding elbCreateHostBinding
		scope := &binding.Scope
		if err := rows.Scan(&ordinal, &binding.TaskID, &binding.InstanceID, &binding.Backend.IP,
			&scope.AppID, &scope.ProjectID, &scope.Account, &scope.AccountName, &scope.Region, &scope.SecurityArea); err != nil {
			return nil, err
		}
		var ok bool
		binding.Backend.IP, ok = elbCreateBackendAddress(binding.Backend.IP)
		if ordinal != len(bindings)+1 || ordinal > len(lookups) || !ok ||
			!validHistoricalEC2ID(binding.TaskID) || !validHistoricalEC2ID(binding.InstanceID) {
			return nil, errELBCreateScope
		}
		lookup := lookups[ordinal-1]
		binding.LookupTaskID, binding.Backend.HostName = lookup.taskID, lookup.hostName
		bindings = append(bindings, binding)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(bindings) != len(lookups) {
		return nil, errELBCreateScope
	}
	return bindings, nil
}

func (s service) checkELBCreateHosts(ctx context.Context, tx *sql.Tx, app string, expected []elbCreateHostBinding) error {
	lookups := make([]elbCreateHostLookup, len(expected))
	for i, previous := range expected {
		lookups[i] = elbCreateHostLookup{previous.Backend.HostName, previous.LookupTaskID}
	}
	current, err := readELBCreateHosts(ctx, tx, app, lookups)
	if err != nil {
		return err
	}
	for i, previous := range expected {
		if previous != current[i] {
			return errELBCreateScope
		}
	}
	return nil
}
