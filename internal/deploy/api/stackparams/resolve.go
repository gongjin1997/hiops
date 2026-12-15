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
	"hiops/internal/delivery/parameter"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

type Definition struct {
	Key, Kind, Default string
	Sensitive          bool
}

type Binding struct {
	Env, App, Actor, Subject string
	Request                  StackParameterPreviewRequest
}

var (
	errPermission = errors.New("stack parameter read denied")
	errChanged    = errors.New("stack parameter selection changed")
	errManual     = errors.New("unknown manual key")
	// Installations without a shared credential key require refresh on restart.
	processKey = rand.Text()
)

func (b Binding) allow(ctx context.Context, tx *sql.Tx, grant string) error {
	if b.Actor == "" || b.App == "" || b.Env == "" || b.Subject == store.SubjectTypeServiceAccount || store.SubjectTypeFromContext(ctx) == store.SubjectTypeServiceAccount {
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
func stabilize(ctx context.Context, tx *sql.Tx, labels bool) error {
	query := "LOCK TABLE delivery_parameter_versions IN SHARE MODE NOWAIT"
	if labels {
		query = "LOCK TABLE config_labels,config_items IN SHARE MODE NOWAIT"
	}
	_, err := tx.ExecContext(ctx, query)
	var pg *pq.Error
	if errors.As(err, &pg) && pg.Code == "55P03" {
		return errChanged
	}
	return err
}

type sources struct {
	Labels   []configcenter.StackLabel
	Values   []configcenter.StackValue
	Global   bool
	Defaults []parameter.StackDefault
}

func (b Binding) read(ctx context.Context, tx *sql.Tx, keys []string, lock bool) (sources, error) {
	var s sources
	for _, p := range []string{perm.PermDeployTemplateRead, perm.PermDeployStackExecute} {
		if err := b.allow(ctx, tx, p); err != nil {
			return s, err
		}
	}
	var bound bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())`, b.Env).Scan(&bound)
	if err != nil {
		return s, err
	}
	if !bound {
		return s, sql.ErrNoRows
	}
	if len(b.Request.ConfigLabelIDs) > 0 {
		if err = b.allow(ctx, tx, perm.PermConfigItemRead); err != nil {
			return s, err
		}
		if lock {
			if err = stabilize(ctx, tx, true); err != nil {
				return s, err
			}
		}
		s.Labels, s.Values, err = configcenter.ReadStackLabels(ctx, tx, b.App, b.Env, b.Request.ConfigLabelIDs, keys)
		return s, err
	}
	// The environment row is already held FOR SHARE by templateScope.begin
	// during admission. A disabled switch never consults global values.
	err = tx.QueryRowContext(ctx, `SELECT local_deployment_parameters FROM env_environments WHERE id=$1`, b.Env).Scan(&s.Global)
	if err != nil || !s.Global || len(keys) == 0 {
		return s, err
	}
	if err = b.allow(ctx, tx, perm.PermDeliveryParamRead); err != nil {
		return s, err
	}
	if lock {
		if err = stabilize(ctx, tx, false); err != nil {
			return s, err
		}
	}
	s.Defaults, err = parameter.ReadStackDefaults(ctx, tx, b.App, keys)
	return s, err
}

func protected(v string) bool {
	return strings.HasPrefix(v, keyring.AESValuePrefix) || strings.HasPrefix(v, keyring.SM4ValuePrefix) || strings.HasPrefix(v, httpx.LegacySecretPrefix)
}

func normalize(kind, value string, global bool) (string, bool) {
	if value == "" || protected(value) {
		return "", false
	}
	switch kind {
	case contract.ParamTypeString:
		return value, true
	case contract.ParamTypeAPIBool:
		v, provided, ok := contract.ParseStrictBoolValue(value)
		return strconv.FormatBool(v), provided && ok
	case contract.ParamTypeAPIHost:
		if global && !strings.HasPrefix(strings.TrimSpace(value), "[") {
			value = strings.TrimRight(strings.NewReplacer(";", ",", " ", ",").Replace(value), ",")
		}
		val, provided, ok := contract.FormatHostParamValue(value)
		return val, provided && ok
	}
	return "", false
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
	text, ok := normalize(item.Type, value, source == "global")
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
	matches := map[string][]configcenter.StackValue{}
	globals := map[string]parameter.StackDefault{}
	for _, l := range s.Labels {
		labels[l.ID] = l.Name
	}
	for _, x := range s.Values {
		matches[x.Key] = append(matches[x.Key], x)
	}
	for _, x := range s.Defaults {
		globals[x.Key] = x
	}
	for _, d := range defs {
		item := StackParameterItem{Key: d.Key, Type: d.Kind}
		rows := matches[d.Key]
		g, hasGlobal := globals[d.Key]
		switch {
		case d.Sensitive:
			item.block(protectedSource)
		case manual[d.Key]:
			item.Source = "manual"
		case len(rows) > 1:
			item.block(conflict)
		case len(rows) == 1:
			x := rows[0]
			if !x.Value.Valid || labels[x.Label] == "" || !(d.Kind == "string" && x.Kind == "string" || d.Kind == "host" && x.Kind == "hosts") {
				item.block(invalidSource)
			} else {
				item.set("label", x.Value.String)
				if item.Issue == "" {
					item.LabelID, item.LabelName = x.Label, labels[x.Label]
				}
			}
		case hasGlobal:
			if !g.Value.Valid {
				item.block(protectedSource)
			} else {
				item.set("global", g.Value.String)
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
				valid = present && ok && !protected(s)
			case "string":
				s, ok := v.(string)
				valid = ok && s != "" && !protected(s)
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

// ProtectedKeys keeps protection flags from legacy parameter declarations.
func ProtectedKeys(doc map[string]any) map[string]bool {
	// Legacy normalization discards unknown protection metadata. Do not
	// turn that loss into a displayable default or a new source lookup.
	protected := map[string]bool{}
	for _, group := range []string{"parameters", "stepParams", "declaredVars"} {
		records, _ := doc[group].([]any)
		for _, record := range records {
			entry, _ := record.(map[string]any)
			for name, flag := range entry {
				switch strings.ToLower(name) {
				case "sensitive", "encrypted", "encrypt", "protected":
					if flag == false {
						continue
					}
				case "secretencb64", "secretvalue", "encryptedvalue", "ciphertext":
				default:
					continue
				}
				for _, alias := range []string{"key", "name", "varName"} {
					if key, ok := entry[alias].(string); ok {
						protected[strings.TrimSpace(key)] = true
					}
				}
			}
		}
	}

	return protected
}
