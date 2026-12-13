package group

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

var errReadDeploymentDefaults = errors.New("read deployment defaults outside the transaction")

const protectedDefaultDenied = "读取受保护的全局默认值需要本环境解密权限"

func (s Service) canDecryptDeploymentDefaults(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	if actor == "" || s.AuthorizeProtectedParameterDefaults == nil {
		return false, nil
	}
	return s.AuthorizeProtectedParameterDefaults(ctx, tx, actor)
}

type DeploymentDefaultInputs struct {
	service    Service
	app, actor string
	localOnly  bool
	queried    bool
	queryError error
	remote     []contract.Document
	selected   bool
	binding    string
	protected  bool
}

func (s Service) LocalDeploymentDefaults(app, actor, action string) *DeploymentDefaultInputs {
	if action == "" || actor == "" || runconfig.New(s.Service).LocalParameterBinding(app) == "" || s.AuthorizeParameterDefaults == nil {
		return nil
	}
	return &DeploymentDefaultInputs{service: s, app: app, actor: actor, localOnly: true}
}

// Admission can discover that a required input is supplied by Runtime. Release
// the transaction before that call, then repeat admission against current rows
// and permissions. The list request is scoped to the app, irrespective of the
// templates and requirement names encountered on the second pass.
func (s Service) AdmitWithDeploymentDefaults(ctx context.Context, app, actor string,
	submit func(*sql.Tx, *DeploymentDefaultInputs) (contract.Document, error)) (contract.Document, error) {
	defaults := DeploymentDefaultInputs{service: s, app: app, actor: actor}
	attempt := func() (contract.Document, error) {
		tx, err := s.LockWrites(ctx)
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
	return result, err
}

func MergeDeploymentInputs(defaults, explicit map[string]contract.Document) map[string]contract.Document {
	if len(defaults) == 0 {
		return explicit
	}
	merged := maps.Clone(defaults)
	maps.Copy(merged, explicit)
	return merged
}

func (d *DeploymentDefaultInputs) forModel(ctx context.Context, tx *sql.Tx, model contract.Document, explicit map[string]contract.Document) (map[string]contract.Document, error) {
	requirements := model.Objects("stepParams")
	flag := model.String("defaultFlageId")
	if len(requirements) == 0 || flag == "" {
		return nil, nil
	}
	if flag == "global" {
		return d.GlobalInputs(ctx, tx, requirements, explicit)
	}
	values, err := GroupConfigurationInputs(ctx, tx, d.app, flag)
	if err != nil {
		return nil, err
	}
	for _, requirement := range requirements {
		key := requirement.String("name")
		value := values[key]
		reqType, _ := contract.NormalizeLegacyParamType(requirement.String("type"))
		if explicit[key] == nil && value != nil && value["value"] != nil && value.String("type") == contract.ParamTypeString {
			switch reqType {
			case contract.ParamTypeHosts:
				hosts, err := deploymentDefaultHosts(value.String("value"), ",")
				if err != nil {
					return nil, err
				}
				value["type"], value["value"] = contract.ParamTypeHosts, hosts
			case contract.ParamTypeBoolean:
				boolVal, provided, ok := contract.ParseStrictBoolValue(value["value"])
				if !ok {
					return nil, contract.ModelError("默认配置参数的布尔值仅支持 true 或 false")
				}
				if !provided {
					delete(values, key)
					continue
				}
				value["type"], value["value"] = contract.ParamTypeBoolean, boolVal
			}
		}
	}
	return values, nil
}

func (d *DeploymentDefaultInputs) GlobalInputs(ctx context.Context, tx *sql.Tx, requirements []contract.Document,
	explicit map[string]contract.Document) (map[string]contract.Document, error) {
	required := make(map[string]string, len(requirements))
	for _, param := range requirements {
		name := param.String("name")
		if _, seen := required[name]; name != "" && explicit[name] == nil && !seen {
			required[name] = param.String("type")
		}
	}
	if len(required) == 0 {
		return nil, nil
	}
	rows, err := d.readGlobalRows(ctx, tx, required)
	if err != nil {
		return nil, err
	}
	result := make(map[string]contract.Document, len(required))
	for _, row := range rows {
		key := strings.ReplaceAll(strings.ReplaceAll(row.String("key"), "-", "_"), ".", "_")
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
		value := row.String("value")
		normKind, knownKind := contract.NormalizeLegacyParamType(kind)
		if !knownKind {
			normKind = kind
		}
		input := contract.Document{"key": key, "type": normKind, "value": value}
		switch normKind {
		case contract.ParamTypeHosts:
			hosts, err := deploymentDefaultHosts(value, ",; ")
			if err != nil {
				return nil, err
			}
			input["value"] = hosts
		case contract.ParamTypeBoolean:
			boolVal, provided, ok := contract.ParseStrictBoolValue(row["value"])
			if !ok {
				return nil, contract.ModelError("全局参数默认布尔值仅支持 true 或 false")
			}
			if !provided {
				continue
			}
			input["value"] = boolVal
		}
		result[key] = input
	}
	return result, nil
}

func (d *DeploymentDefaultInputs) authorizeSensitive(ctx context.Context, tx *sql.Tx) error {
	allowed, err := d.service.canDecryptDeploymentDefaults(ctx, tx, d.actor)
	if err != nil {
		return err
	}
	if !allowed {
		return contract.ModelError(protectedDefaultDenied)
	}
	return nil
}

func (d *DeploymentDefaultInputs) readGlobalRows(ctx context.Context, tx *sql.Tx, required map[string]string) ([]contract.Document, error) {
	rc := runconfig.New(d.service.Service)
	if !d.selected {
		binding, err := rc.EnvironmentParameters(ctx, tx, d.app)
		if err != nil {
			return nil, err
		}
		d.binding, d.selected = binding, true
	}
	if d.binding == "" {
		return nil, nil
	}
	if d.actor == "" || d.service.AuthorizeParameterDefaults == nil {
		return nil, contract.ModelError("读取本环境的全局参数默认值需要经授权的操作账号")
	}
	allowed, err := d.service.AuthorizeParameterDefaults(ctx, tx, d.actor)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, contract.ModelError("当前操作人无权读取本环境的全局参数默认值")
	}
	if d.binding != "" {
		values, err := rc.EnvironmentParameterDefaults(ctx, tx, d.app, slices.Sorted(maps.Keys(required)), func() error { return d.authorizeSensitive(ctx, tx) })
		if err != nil {
			return nil, err
		}
		rows := make([]contract.Document, 0, len(values))
		for _, key := range slices.Sorted(maps.Keys(values)) {
			rows = append(rows, contract.Document{"key": key, "value": values[key]["value"], "protected": values[key]["protected"]})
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
			return nil, contract.ModelError("全局参数默认主机列表包含空主机名")
		}
		hosts[i] = map[string]any{"hostName": host}
	}
	return hosts, nil
}
