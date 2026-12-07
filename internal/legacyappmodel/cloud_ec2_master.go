package legacyappmodel

import (
	"context"
	"net/netip"
	"strings"
	"time"
)

// selectEC2Master resolves the original Runtime master directory after the
// deployment record has been reserved. Changing directory contents never
// changes the request identity used to deduplicate the compute submission.
func (s service) selectEC2Master(ctx context.Context, task document) error {
	cloud := s.provider.cloudRuntime
	cfg := cloud.catalog
	if cfg.EC2MasterQueryKey == "" || task.string("managedLifecycle") != "true" {
		return nil
	}
	actor := task.string("createdBy")
	if !validCloudComputeID(actor) {
		return modelError("云主机任务缺少有效的 Master 查询操作人")
	}
	result, err := cloud.saltOperation(ctx, cfg.EC2MasterAppID, actor, cfg.EC2MasterQueryKey,
		document{"status": "ok", "enterprise": task["enterprise"]}, 8*time.Second)
	if err != nil {
		return modelError("未确认原云主机 Master 查询")
	}
	selected, err := matchEC2Master(result.objects("list"), task)
	if err != nil {
		return err
	}
	if selected == nil {
		return nil
	}
	task["masterId"], task["masterIp"] = selected["id"], selected["masterIp"]
	return nil
}

func matchEC2Master(masters []document, task document) (document, error) {
	requested, area, enterprise := task.string("masterId"), task.string("securityArea"), task.string("enterprise")
	if len(masters) > 1000 {
		return nil, modelError("原 Master 目录超过允许范围")
	}
	var first, preferred document
	for _, master := range masters {
		if !validCloudComputeID(master.string("id")) || master.string("enterprise") != "" && master.string("enterprise") != enterprise {
			continue
		}
		if _, err := netip.ParseAddr(master.string("masterIp")); err != nil {
			continue
		}
		if active := master.string("status"); active != "" && !strings.EqualFold(active, "ok") {
			continue
		}
		if requested != "" {
			if master.string("id") == requested {
				return master, nil
			}
			continue
		}
		if first == nil {
			first = master
		}
		if preferred == nil && area != "" && master.string("securityArea") == area {
			preferred = master
		}
	}
	if requested != "" {
		return nil, modelError("指定 Master 不在当前企业的可用目录")
	}
	if area == "" {
		return nil, nil
	}
	if preferred != nil {
		return preferred, nil
	}
	return first, nil
}
