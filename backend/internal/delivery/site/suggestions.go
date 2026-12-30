package site

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/version"
	"hiops/internal/store"
)

var errSuggestionChanged = errors.New("配置来源或工程参数已变化，请刷新后重新核对")

// 只向未保存的参数提供建议。可选来源不可用时，仍然允许手填和保存。
func (s *Service) environmentParamSuggestions(ctx context.Context, envID string, defs []version.ParamDefinition, params []ParamValueView) []ParamSuggestion {
	if s.OpenEnvDB == nil || len(defs) == 0 {
		return nil
	}
	saved := make(map[string]bool, len(params))
	for _, p := range params {
		saved[paramLookupKey(p.Scope, p.Service, p.Key)] = true
	}
	db, err := s.OpenEnvDB(ctx, envID)
	if err != nil || db == nil {
		return nil
	}
	values, _ := suggestions(ctx, db, defs, func(k string) bool { return !saved[k] })
	return values
}

func suggestions(ctx context.Context, db store.Queryer, defs []version.ParamDefinition, include func(string) bool) ([]ParamSuggestion, error) {
	var keys []configcenter.ParameterKey
	for _, d := range defs {
		if !d.IsSensitive() && include(paramLookupKey(d.Scope, d.Service, d.Key)) {
			keys = append(keys, configcenter.ParameterKey{Service: d.Service, Key: d.Key})
		}
	}
	rows, err := configcenter.ReadParameters(ctx, db, keys, nil)
	if err != nil {
		return nil, err
	}
	var out []ParamSuggestion
	for _, d := range defs {
		items := rows[configcenter.ParameterKey{Service: d.Service, Key: d.Key}]
		if len(items) != 1 {
			continue
		}
		x := items[0]
		if x.Protected || strings.TrimSpace(x.Value) == "" || d.ValueIssue(x.Value) != "" {
			continue
		}
		out = append(out, ParamSuggestion{Key: d.Key, Scope: d.Scope, Service: d.Service, Value: x.Value,
			ConfigSource: ConfigSource{ID: x.ID, Revision: x.Revision, Service: x.Service}})
	}
	return out, nil
}

// 确认时在同一事务中读取环境配置和写入产品规划。来源只在此次采用时关联，
// 不把配置的后续变更传播到已确认的规划或正在执行的工程。
func adoptParameters(ctx context.Context, tx *sql.Tx, env string, pv *version.SitePlanVersion, inputs []ParamValueInput) error {
	requested := map[string]*ParamValueInput{}
	for i, p := range inputs {
		if p.ConfigSource != nil {
			requested[paramLookupKey(p.Scope, p.Service, p.Key)] = &inputs[i]
		}
	}
	if len(requested) == 0 {
		return nil
	}
	return store.InEnvironment(ctx, tx, env, func() error {
		if err := configcenter.LockParameters(ctx, tx); err != nil {
			if errors.Is(err, configcenter.ErrParametersBusy) {
				return errSuggestionChanged
			}
			return err
		}
		values, err := suggestions(ctx, tx, pv.Parameters, func(k string) bool { return requested[k] != nil })
		if err != nil {
			return err
		}
		for _, s := range values {
			k := paramLookupKey(s.Scope, s.Service, s.Key)
			p := requested[k]
			if p == nil || *p.ConfigSource != s.ConfigSource {
				return errSuggestionChanged
			}
			p.Value = s.Value
			delete(requested, k)
		}
		if len(requested) > 0 {
			return errSuggestionChanged
		}
		return nil
	})
}
