package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
)

var errReadDeploymentDefaults = errors.New("read deployment defaults outside the transaction")

const protectedDefaultDenied = "读取受保护的全局默认值需要本环境解密权限"

func (s service) canDecryptDeploymentDefaults(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	if actor == "" || s.authorizeProtectedParameterDefaults == nil {
		return false, nil
	}
	return s.authorizeProtectedParameterDefaults(ctx, tx, actor)
}

type deploymentDefaultInputs struct {
	service    service
	app, actor string
	localOnly  bool
	queried    bool
	queryError error
	remote     []document
	selected   bool
	binding    string
	protected  bool
}

func (s service) localDeploymentDefaults(app, actor, action string) *deploymentDefaultInputs {
	if action == "" || actor == "" || s.localParameterBinding(app) == "" || s.authorizeParameterDefaults == nil {
		return nil
	}
	return &deploymentDefaultInputs{service: s, app: app, actor: actor, localOnly: true}
}

// Admission can discover that a required input is supplied by Runtime. Release
// the transaction before that call, then repeat admission against current rows
// and permissions. The list request is scoped to the app, irrespective of the
// templates and requirement names encountered on the second pass.
func (s service) admitWithDeploymentDefaults(ctx context.Context, app, actor string,
	submit func(*sql.Tx, *deploymentDefaultInputs) (document, error)) (document, error) {
	defaults := deploymentDefaultInputs{service: s, app: app, actor: actor}
	attempt := func() (document, error) {
		tx, err := s.lockWrites(ctx)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		current := defaults
		result, err := submit(tx, &current)
		if err != nil {
			return nil, err
		}
		return result, tx.Commit()
	}
	result, err := attempt()
	if !errors.Is(err, errReadDeploymentDefaults) {
		return result, err
	}
	defaults.queried = true
	defaults.remote, defaults.queryError = s.provider.runtimeGlobalParameterQuery(app).listDefaults(ctx)
	return attempt()
}

func mergeDeploymentInputs(defaults, explicit map[string]document) map[string]document {
	if len(defaults) == 0 {
		return explicit
	}
	merged := maps.Clone(defaults)
	maps.Copy(merged, explicit)
	return merged
}

func (d *deploymentDefaultInputs) forModel(ctx context.Context, tx *sql.Tx, model document, explicit map[string]document) (map[string]document, error) {
	requirements := model.objects("stepParams")
	flag := model.string("defaultFlageId")
	if len(requirements) == 0 || flag == "" {
		return nil, nil
	}
	if flag == "global" {
		return d.globalInputs(ctx, tx, requirements, explicit)
	}
	values, err := groupConfigurationInputs(ctx, tx, d.app, flag)
	if err != nil {
		return nil, err
	}
	for _, requirement := range requirements {
		key := requirement.string("name")
		value := values[key]
		if explicit[key] == nil && requirement.string("type") == "hosts" && value.string("type") == "string" {
			hosts, err := deploymentDefaultHosts(value.string("value"), ",")
			if err != nil {
				return nil, err
			}
			value["type"], value["value"] = "hosts", hosts
		}
	}
	return values, nil
}

func (d *deploymentDefaultInputs) globalInputs(ctx context.Context, tx *sql.Tx, requirements []document,
	explicit map[string]document) (map[string]document, error) {
	required := make(map[string]string, len(requirements))
	for _, param := range requirements {
		name := param.string("name")
		if _, seen := required[name]; name != "" && explicit[name] == nil && !seen {
			required[name] = param.string("type")
		}
	}
	if len(required) == 0 {
		return nil, nil
	}
	rows, err := d.readGlobalRows(ctx, tx, required)
	if err != nil {
		return nil, err
	}
	result := make(map[string]document, len(required))
	for _, row := range rows {
		key := strings.ReplaceAll(strings.ReplaceAll(row.string("key"), "-", "_"), ".", "_")
		kind, needs := required[key]
		if !needs || result[key] != nil || row["value"] == nil {
			continue
		}
		if row["protected"] == true {
			if d.binding == "" {
				if err := d.authorizeSensitive(ctx, tx); err != nil {
					return nil, err
				}
			}
			d.protected = true
		}
		value := row.string("value")
		input := document{"key": key, "type": kind, "value": value}
		if kind == "hosts" {
			hosts, err := deploymentDefaultHosts(value, ",; ")
			if err != nil {
				return nil, err
			}
			input["value"] = hosts
		}
		result[key] = input
	}
	return result, nil
}

func (d *deploymentDefaultInputs) authorizeSensitive(ctx context.Context, tx *sql.Tx) error {
	allowed, err := d.service.canDecryptDeploymentDefaults(ctx, tx, d.actor)
	if err != nil {
		return err
	}
	if !allowed {
		return modelError(protectedDefaultDenied)
	}
	return nil
}

func (d *deploymentDefaultInputs) readGlobalRows(ctx context.Context, tx *sql.Tx, required map[string]string) ([]document, error) {
	if !d.selected {
		binding, err := d.service.environmentParameters(ctx, tx, d.app)
		if err != nil {
			return nil, err
		}
		d.binding, d.selected = binding, true
	}
	if d.binding == "" && (d.localOnly || d.service.provider.runtimeGlobalParameterQuery(d.app) == nil) {
		return nil, nil
	}
	if d.actor == "" || d.service.authorizeParameterDefaults == nil {
		return nil, modelError("读取本环境的全局参数默认值需要经授权的操作账号")
	}
	allowed, err := d.service.authorizeParameterDefaults(ctx, tx, d.actor)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, modelError("当前操作人无权读取本环境的全局参数默认值")
	}
	if d.binding != "" {
		values, err := d.service.environmentParameterDefaults(ctx, tx, d.app, slices.Sorted(maps.Keys(required)), func() error { return d.authorizeSensitive(ctx, tx) })
		if err != nil {
			return nil, err
		}
		rows := make([]document, 0, len(values))
		for _, key := range slices.Sorted(maps.Keys(values)) {
			rows = append(rows, document{"key": key, "value": values[key]["value"], "protected": values[key]["protected"]})
		}
		return rows, nil
	}
	if !d.queried {
		return nil, errReadDeploymentDefaults
	}
	return d.remote, d.queryError
}

func deploymentDefaultHosts(value, separators string) ([]any, error) {
	separated := strings.Map(func(c rune) rune {
		if strings.ContainsRune(separators, c) {
			return ','
		}
		return c
	}, value)
	hostnames := strings.Split(separated, ",")
	// Java String.split with the default limit drops trailing empty parts.
	for value != "" && len(hostnames) != 0 && hostnames[len(hostnames)-1] == "" {
		hostnames = hostnames[:len(hostnames)-1]
	}
	hosts := make([]any, len(hostnames))
	for i, host := range hostnames {
		if host == "" {
			return nil, modelError("全局参数默认主机列表包含空主机名")
		}
		hosts[i] = map[string]any{"hostName": host}
	}
	return hosts, nil
}
