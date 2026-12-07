package legacyagent

import (
	"net/http"
	"strings"
)

type operation struct {
	path string
	read bool
	call func(*http.Request, doc) (doc, error)
}

func (s Service) operations() []operation {
	out := []operation{
		{"agent/query", true, s.queryAgents},
		{"agent/queryByAdmin", true, s.queryAgents},
		{"agent/detail", true, s.detail},
		{"agent/save", false, s.save},
		{"agent/update", false, s.update},
		{"agent/delete", false, s.deleteAgent},
		{"agent/batchDelete", false, s.batchDeleteAgents},
		{"agent/upload", false, s.uploadAgents},
		{"agent/query/routerPath", true, s.agentPath},
		{"agent/queryAllByRouter", true, s.agentsByRouter},
		{"hostgroup/query/routerPath", true, s.groupPath},
		{"master/save", false, s.saveMaster},
		{"master/detail", true, s.masterDetail},
		{"master/onlineSecArea", true, s.onlineAreas},
		{"master/delete", false, func(r *http.Request, in doc) (doc, error) { return s.deleteHost(r, masters, in) }},
		{"master/update", false, func(r *http.Request, in doc) (doc, error) { return s.updateHost(r, masters, in) }},
		{"router/save", false, s.saveRouter},
		{"router/detail", true, s.routerDetail},
		{"router/queryAllPath", true, s.allRouterPaths},
		{"router/delete", false, func(r *http.Request, in doc) (doc, error) { return s.deleteHost(r, routers, in) }},
		{"router/update", false, func(r *http.Request, in doc) (doc, error) { return s.updateHost(r, routers, in) }},
		{"hostgroup/save", false, s.saveHostGroup},
		{"hostgroup/query", true, func(r *http.Request, in doc) (doc, error) { return s.queryRelated(r, groupAgents, in) }},
		{"hostgroup/addAgent", false, func(r *http.Request, in doc) (doc, error) { return s.changeRelation(r, groupAgents, in, true) }},
		{"hostgroup/deleteAgent", false, func(r *http.Request, in doc) (doc, error) { return s.changeRelation(r, groupAgents, in, false) }},
		{"business/save", false, s.saveBusiness},
		{"business/query", true, func(r *http.Request, in doc) (doc, error) { return s.queryRelated(r, businessPlugins, in) }},
		{"business/addPlugin", false, func(r *http.Request, in doc) (doc, error) { return s.changeRelation(r, businessPlugins, in, true) }},
		{"business/deletePlugin", false, func(r *http.Request, in doc) (doc, error) { return s.changeRelation(r, businessPlugins, in, false) }},
		{"plugin/save", false, func(r *http.Request, in doc) (doc, error) { return s.writePlugin(r, in, false) }},
		{"plugin/update", false, func(r *http.Request, in doc) (doc, error) { return s.writePlugin(r, in, true) }},
		{"operateLog/save", false, func(r *http.Request, in doc) (doc, error) { return s.directorySave(r, logs, in) }},
	}
	for _, entry := range []struct {
		prefix                string
		table                 table
		query, update, delete bool
	}{{"hostgroup", groups, false, true, true}, {"business", business, false, true, true}, {"plugin", plugins, true, false, true}, {"operateLog", logs, true, true, true}, {"master", masters, true, false, false}, {"router", routers, true, false, false}} {
		t := entry.table
		if entry.delete {
			out = append(out, operation{entry.prefix + "/delete", false, func(r *http.Request, in doc) (doc, error) { return s.directoryDelete(r, t, in) }})
		}
		if entry.update {
			out = append(out, operation{entry.prefix + "/update", false, func(r *http.Request, in doc) (doc, error) { return s.directoryUpdate(r, t, in) }})
		}
		if entry.query {
			out = append(out, operation{entry.prefix + "/query", true, func(r *http.Request, in doc) (doc, error) { return s.queryDirectory(r, t, in) }})
		}
	}
	for _, target := range []struct {
		kind  string
		table table
	}{{"agent", agentTable}, {"master", masters}, {"router", routers}} {
		actions := []string{"install", "scan", "start", "stop", "uninstall", "upgrade"}
		if target.kind != "master" {
			actions = append(actions, "refresh")
		}
		for _, action := range actions {
			out = append(out, operation{target.kind + "/" + action, false, func(r *http.Request, in doc) (doc, error) {
				return s.lifecycle(r, target.table, target.kind, action, in)
			}})
		}
	}
	return out
}

// IsRead classifies legacy read methods that use POST for JSON parameters.
func IsRead(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	path := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/liveops/foundation/api/"), "/liveops/agent-platform/api/")
	for _, op := range (Service{}).operations() {
		if op.path == path {
			return op.read
		}
	}
	return false
}
