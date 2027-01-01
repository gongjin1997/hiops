// Package region 按网段、主机名和标签把主机归到区域、安全域和业务节点。
package region

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/lib/pq"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

const (
	maxPriority   = 100000
	maxConditions = 64
	maxLabels     = 32
	maxText       = 255
)

// RegionRuleInput 是规则能改的内容，修改时整条替换。写了的几种条件要同时满足，
// 同一种条件里有一个满足就行，标签要全部满足。
type RegionRuleInput struct {
	Name             string            `json:"name" label:"规则名称" required:"true" minLength:"1" maxLength:"128"`
	Priority         int               `json:"priority" label:"优先级" required:"true" minimum:"1" maximum:"100000" desc:"数字小的先匹配，命中一条就不再往下看。"`
	Enabled          bool              `json:"enabled" label:"启用" required:"true"`
	CIDRs            []string          `json:"cidrs" label:"网段" desc:"例如 10.18.0.0/16，最多 64 个。空行跳过。"`
	HostnamePatterns []string          `json:"hostnamePatterns" label:"主机名" desc:"可以用 * 和 ?，不区分大小写，最多 64 个。空行跳过。"`
	Labels           map[string]string `json:"labels" label:"标签" desc:"最多 32 个。"`
	RegionID         string            `json:"regionId" label:"归到哪个区域" desc:"区域、安全域和业务节点至少填一项，不填的那一项不改。"`
	SecurityZoneID   string            `json:"securityZoneId" label:"归到哪个安全域" desc:"只填安全域时，区域跟着安全域走。"`
	TopologyNodeID   string            `json:"topologyNodeId" label:"归到哪个业务节点"`
	Description      string            `json:"description" label:"说明" maxLength:"500"`
}

// RegionRule 是一条区域规则。
type RegionRule struct {
	ID string `json:"id" label:"规则编号"`
	RegionRuleInput
	UpdatedBy string    `json:"updatedBy" label:"更新人编号"`
	UpdatedAt time.Time `json:"updatedAt" label:"更新时间"`
}

type RegionRuleList struct {
	Items []RegionRule `json:"items" label:"全部规则" required:"true" desc:"按匹配顺序：优先级小的在前，相同时先建的在前。"`
}

const columns = `id,name,priority,enabled,cidrs,hostname_patterns,labels,
 coalesce(region_id,''),coalesce(zone_id,''),coalesce(topology_node_id,''),description,updated_by,updated_at`

func (r *RegionRule) scan(row interface{ Scan(...any) error }) error {
	var labels []byte
	if err := row.Scan(&r.ID, &r.Name, &r.Priority, &r.Enabled, pq.Array(&r.CIDRs), pq.Array(&r.HostnamePatterns), &labels,
		&r.RegionID, &r.SecurityZoneID, &r.TopologyNodeID, &r.Description, &r.UpdatedBy, &r.UpdatedAt); err != nil {
		return err
	}
	return json.Unmarshal(labels, &r.Labels)
}

// Rules 按匹配顺序读出规则。
func Rules(ctx context.Context, q store.Queryer, env string, enabledOnly bool) ([]RegionRule, error) {
	return store.Rows(ctx, q, func(row *sql.Rows, r *RegionRule) error { return r.scan(row) },
		`SELECT `+columns+` FROM cmdb_region_rules WHERE environment_id=$1 AND (enabled OR NOT $2) ORDER BY priority,created_at,id`, env, enabledOnly)
}

// check 检查并整理一条规则，所有字段的问题一次报全。
func (in *RegionRuleInput) check() error {
	var fields httpx.FieldErrors
	in.Name = fields.Name("name", "规则名称", in.Name, 128)
	in.Description = fields.Note("description", "说明", in.Description, 500)
	if in.Priority < 1 || in.Priority > maxPriority {
		fields.Add("priority", "优先级要在 1 到 100000 之间")
	}
	in.CIDRs = list(&fields, "cidrs", "网段", in.CIDRs, func(text string) (string, string) {
		prefix, err := netip.ParsePrefix(text)
		if err != nil {
			return "", "网段格式不对，例如 10.18.0.0/16"
		}
		return prefix.Masked().String(), ""
	})
	in.HostnamePatterns = list(&fields, "hostnamePatterns", "主机名", in.HostnamePatterns, func(text string) (string, string) {
		if len(text) > maxText || strings.IndexFunc(text, unicode.IsControl) >= 0 {
			return "", "主机名不能超过 255 字节，也不能含控制字符"
		}
		return text, ""
	})
	in.Labels = labels(&fields, in.Labels)
	if !fields.Any() && len(in.CIDRs)+len(in.HostnamePatterns)+len(in.Labels) == 0 {
		fields.Add("cidrs", "网段、主机名和标签至少填一项")
	}
	if in.RegionID+in.SecurityZoneID+in.TopologyNodeID == "" {
		fields.Add("regionId", "区域、安全域和业务节点至少填一项")
	}
	return fields.Err()
}

// list 整理一组条件，空的跳过。clean 返回规范后的值，或者这一项哪里不对。
func list(fields *httpx.FieldErrors, field, label string, items []string, clean func(string) (string, string)) []string {
	out := []string{}
	for i, item := range items {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		value, wrong := clean(item)
		if wrong != "" {
			fields.Add(fmt.Sprintf("%s[%d]", field, i), fmt.Sprintf("第 %d 项%s", i+1, wrong))
		}
		out = append(out, value)
	}
	if len(out) > maxConditions {
		fields.Add(field, fmt.Sprintf("%s最多 %d 个", label, maxConditions))
	}
	return out
}

func labels(fields *httpx.FieldErrors, in map[string]string) map[string]string {
	out := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(in)) {
		name := fields.Line("labels", "标签名", key, 64)
		value := fields.Line("labels", "标签值", in[key], maxText)
		if name == "" || value == "" {
			fields.Add("labels", "标签的名称和值都要填")
		} else if _, taken := out[name]; taken {
			fields.Add("labels", "标签“"+name+"”写了两次")
		}
		out[name] = value
	}
	if len(out) > maxLabels {
		fields.Add("labels", fmt.Sprintf("标签最多 %d 个", maxLabels))
	}
	return out
}
