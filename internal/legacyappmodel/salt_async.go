package legacyappmodel

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func (c *CloudRuntime) saltDirectoryReady() bool {
	settings := c.catalog
	return settings.SaltAPIKey != "" && settings.SaltLoginKey != "" && settings.SaltMasterAppID != "" &&
		filepath.IsAbs(settings.SaltScriptRoot)
}

func (c *CloudRuntime) saltMasterOperation(ctx context.Context, plugin string, body document) (document, error) {
	return c.saltMasterOperationBefore(ctx, plugin, body, nil)
}

func (c *CloudRuntime) saltMasterOperationBefore(ctx context.Context, plugin string, body document, before func(context.Context) (bool, error)) (document, error) {
	master := c.catalog.SaltMasterAppID
	selector := document{}
	if plugin != "" {
		selector["type"] = plugin
	}
	login, err := c.saltOperation(ctx, master, "", c.catalog.SaltLoginKey, selector, 8*time.Second)
	if err != nil {
		return nil, err
	}
	entries := login.objects("return")
	if len(entries) != 1 || entries[0].string("token") == "" {
		return nil, modelError("原 Salt 主控授权响应无效")
	}
	version := ""
	perms, _ := entries[0]["perms"].([]any)
	for _, perm := range perms {
		if v, ok := perm.(string); ok {
			if _, found, matched := strings.Cut(v, "version="); matched {
				version = strings.TrimSpace(found)
			}
		}
	}
	if version == "3000" {
		body["tgt_type"] = "list"
	} else {
		body["expr_form"] = "list"
	}
	if before != nil {
		ok, err := before(ctx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errPackageNotSent
		}
	}
	return c.saltRequest(ctx, master, "", body, 8*time.Second)
}

func (c *CloudRuntime) submitSaltScript(ctx context.Context, host, filename, executionUser, plugin string) (string, error) {
	res, err := c.saltMasterOperation(ctx, plugin, document{"client": "local_async", "fun": "cmd.script", "type": plugin,
		"tgt": []string{host}, "arg": []string{"salt://script/" + filename, "runas=" + executionUser}})
	if err != nil {
		return "", err
	}
	return saltAcceptedJob(res, host)
}

func saltAcceptedJob(res document, host string) (string, error) {
	entries := res.objects("return")
	if len(entries) != 1 || !validCloudComputeID(entries[0].string("jid")) {
		return "", modelError("原 Salt 主控未确认脚本作业")
	}
	minions, _ := entries[0]["minions"].([]any)
	if !slices.Contains(minions, any(host)) {
		return "", modelError("原 Salt 主控未确认目标主机")
	}
	return entries[0].string("jid"), nil
}

func (c *CloudRuntime) lookupSaltScript(ctx context.Context, host, jid, plugin string) (document, error) {
	value, err := c.lookupSaltHost(ctx, host, jid, plugin)
	row, _ := value.(map[string]any)
	return document(row), err
}

func (c *CloudRuntime) lookupSaltHost(ctx context.Context, host, jid, plugin string) (any, error) {
	hosts, err := c.lookupSaltJID(ctx, host, jid, plugin)
	return hosts[host], err
}

func (c *CloudRuntime) lookupSaltJID(ctx context.Context, host, jid, plugin string) (document, error) {
	if !validCloudComputeID(jid) || !validCloudComputeID(host) {
		return nil, modelError("Salt 作业标识无效")
	}
	res, err := c.saltMasterOperation(ctx, plugin, document{"client": "runner", "fun": "jobs.lookup_jid", "jid": jid, "type": plugin})
	if err != nil {
		return nil, err
	}
	values := res.objects("return")
	if len(values) != 1 {
		return nil, modelError("Salt 作业回执无效")
	}
	return values[0], nil
}

func writeSaltScript(root *os.Root, filename, script string) error {
	file, err := root.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
	if err != nil {
		return modelError("无法准备 Salt 主控共享脚本")
	}
	_, err = file.WriteString(script)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		_ = root.Remove(filename)
		return modelError("无法写入 Salt 主控共享脚本")
	}
	return nil
}
