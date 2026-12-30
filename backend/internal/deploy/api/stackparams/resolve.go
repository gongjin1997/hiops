package stackparams

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/configcenter"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
)

type Definition struct {
	Key, Kind, Default string
	Sensitive          bool
}

type Binding struct {
	Env, Actor string
	Request    StackParameterPreviewRequest
}

var (
	errPermission = errors.New("没有堆栈参数读取权限")
	errChanged    = errors.New("堆栈参数选择已变更")
	errManual     = errors.New("未知的手动登记键")
	// Installations without a shared credential key require refresh on restart.
	processKey = rand.Text()
)

func (b Binding) allow(ctx context.Context, tx *sql.Tx, grant string) error {
	if b.Actor == "" || b.Env == "" {
		return errPermission
	}
	d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: b.Actor, EnvID: b.Env, Permission: grant, ScopeType: perm.ScopeEnvironment})
	if err != nil {
		return err
	}
	if !d.Allowed {
		return errPermission
	}
	return nil
}

// Row locks cannot protect a missing key from a concurrent insert. Take a
// short, nonwaiting SHARE lock on the relevant environment tables only for
// final admission. A concurrent writer asks the caller to refresh.
func stabilize(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "LOCK TABLE config_labels,config_items IN SHARE MODE NOWAIT")
	var pg *pq.Error
	if errors.As(err, &pg) && pg.Code == "55P03" {
		return errChanged
	}
	return err
}

type sources struct {
	Labels  []configcenter.Label
	Matches map[string][]configcenter.Parameter
}

func (b Binding) read(ctx context.Context, tx *sql.Tx, keys []string, lock bool) (sources, error) {
	var s sources
	for _, p := range []string{perm.PermDeployTemplateRead, perm.PermDeployStackExecute, perm.PermConfigItemRead} {
		if err := b.allow(ctx, tx, p); err != nil {
			return s, err
		}
	}
	if lock {
		if err := stabilize(ctx, tx); err != nil {
			return s, err
		}
	}
	var err error
	ids := b.Request.ConfigLabelIDs
	s.Labels, err = configcenter.ReadLabels(ctx, tx, ids)
	if err != nil {
		return s, err
	}
	services := make([]string, len(keys))
	if name := b.Request.ServiceName; name != "" {
		for range keys {
			services = append(services, name)
		}
		keys = append(keys, keys...)
	}
	rows, err := configcenter.ReadParameters(ctx, tx, services, keys, ids)
	if err != nil {
		return s, err
	}
	s.Matches = make(map[string][]configcenter.Parameter)
	// 查询已按来源优先级排序。只签入实际命中的修订和同级标签冲突。
	for _, row := range rows {
		if row.LabelID != "" || len(s.Matches[row.Key]) == 0 {
			s.Matches[row.Key] = append(s.Matches[row.Key], row)
		}
	}
	return s, nil
}

func normalize(kind, value string) (string, bool) {
	if value == "" || configcenter.Protected(value) {
		return "", false
	}
	switch kind {
	case contract.ParamTypeString:
		return value, true
	case contract.ParamTypeBool:
		v, provided, ok := contract.ParseStrictBoolValue(value)
		return strconv.FormatBool(v), provided && ok
	case contract.ParamTypeHost:
		names, provided, ok := contract.FormatHostParamValue(hostNames(value))
		return names, provided && ok
	}
	return "", false
}

// hostNames splits a stored host list: names separated by commas, semicolons or spaces.
func hostNames(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ';' || r == ' ' })
}

const (
	invalidSource   = "参数来源不可用或类型不匹配，请检查配置"
	protectedSource = "此参数受保护，不能自动填入堆栈"
	conflict        = "多个配置项匹配，请手填或调整标签"
)

func (item *StackParameterItem) block(issue string) {
	item.Missing = true
	item.Source = "conflict"
	item.Issue = issue
	item.Value = ""
}

func (item *StackParameterItem) set(source, value string) {
	text, ok := normalize(item.Type, value)
	if !ok {
		item.block(invalidSource)
		return
	}
	item.Source, item.Value = source, text
}

func (b Binding) resolve(ctx context.Context, tx *sql.Tx, defs []Definition, lock bool, secret string) (StackParameterPreview, error) {
	out := StackParameterPreview{TemplateRevision: b.Request.TemplateRevision, Items: make([]StackParameterItem, 0, len(defs))}
	manual := make(map[string]bool, len(b.Request.ManualKeys))
	for _, k := range b.Request.ManualKeys {
		manual[k] = true
	}
	var keys []string
	seen := 0
	for _, d := range defs {
		if manual[d.Key] {
			seen++
			continue
		}
		if !d.Sensitive {
			keys = append(keys, d.Key)
		}
	}
	if seen != len(manual) {
		return out, errManual
	}
	s, err := b.read(ctx, tx, keys, lock)
	if err != nil {
		return out, err
	}
	labels := map[string]string{}
	for _, l := range s.Labels {
		labels[l.ID] = l.Name
	}
	for _, d := range defs {
		item := StackParameterItem{Key: d.Key, Type: d.Kind}
		rows := s.Matches[d.Key]
		switch {
		case d.Sensitive:
			item.block(protectedSource)
		case manual[d.Key]:
			item.Source = "manual"
		case len(rows) > 1:
			item.block(conflict)
		case len(rows) == 1:
			x := rows[0]
			switch {
			case x.Protected:
				item.block(protectedSource)
			case x.LabelID != "":
				if item.set("label", x.Value); item.Issue == "" {
					item.LabelID, item.LabelName = x.LabelID, labels[x.LabelID]
				}
			case x.Service != "":
				item.set("service", x.Value)
			default:
				item.set("environment", x.Value)
			}
		case d.Default != "":
			item.set("default", d.Default)
		default:
			item.Source = "missing"
			item.Missing = true
		}
		out.Items = append(out.Items, item)
	}
	// Never sign a protected value. The selector and subject are part of the
	// MAC, including manual keys but never the user's submitted manual values.
	if secret == "" {
		secret = processKey
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("deploy.stack.parameter-preview.v1\x00"))
	if err = json.NewEncoder(mac).Encode([]any{b, s, out.Items}); err != nil {
		return out, err
	}
	out.ParameterSourceRevision = hex.EncodeToString(mac.Sum(nil))
	return out, nil
}

// Resolve projects a preview or compares the exact same selection when
// preparing or admitting an opt-in stack. Invalidations precede field errors.
func (b Binding) Resolve(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, defs []Definition, secret, expected string, lock bool) (StackParameterPreview, bool) {
	result, err := b.resolve(ctx, tx, defs, lock, secret)
	switch {
	case errors.Is(err, errPermission):
		httpx.Fail(w, 403, "当前账号无权读取所选参数来源或创建堆栈")
	case errors.Is(err, errManual):
		httpx.FailField(w, "manualKeys", "手填键必须是模板已声明的参数")
	case errors.Is(err, sql.ErrNoRows) && expected == "":
		httpx.Fail(w, 404, "当前环境找不到所选配置标签或参数来源")
	case errors.Is(err, errChanged) || errors.Is(err, sql.ErrNoRows):
		Changed(w)
	case err != nil:
		httpx.InternalError(w, err)
	case expected != "" && !hmac.Equal([]byte(result.ParameterSourceRevision), []byte(expected)):
		Changed(w)
	default:
		return result, true
	}
	return StackParameterPreview{}, false
}

func Changed(w http.ResponseWriter) {
	httpx.FailCode(w, 409, httpx.ErrCodeConflict, "模板、参数来源或手填键已变化，请保留手填内容并刷新参数", map[string]any{"field": "parameterSourceRevision"})
}

// Values combines only unprotected choices with the submitted manual values.
// The caller still validates them with ResolveStackParameters.
func (p StackParameterPreview) Values(fields *httpx.FieldErrors, inputs map[string]json.RawMessage) map[string]json.RawMessage {
	raw := map[string]json.RawMessage{}
	for _, it := range p.Items {
		k := it.Key
		switch {
		case it.Issue != "":
			fields.Add("parameters."+k, it.Issue)
		case it.Source == "manual":
			input := inputs[k]
			var v any
			if json.Unmarshal(input, &v) != nil {
				fields.Add("parameters."+k, "请填写有效手填值")
				continue
			}
			var valid bool
			switch it.Type {
			case "bool":
				_, present, ok := contract.ParseStrictBoolValue(v)
				valid = present && ok
			case "host":
				s, present, ok := contract.FormatHostParamValue(v)
				valid = present && ok && !configcenter.Protected(s)
			case "string":
				s, ok := v.(string)
				valid = ok && s != "" && !configcenter.Protected(s)
			}
			if !valid {
				fields.Add("parameters."+k, "请填写有效手填值或清除覆盖")
				continue
			}
			raw[k] = input
		case !it.Missing:
			raw[k], _ = json.Marshal(it.Value)
		}
	}
	return raw
}
