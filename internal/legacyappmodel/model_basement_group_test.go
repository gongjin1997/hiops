package legacyappmodel

import "testing"

func TestModelBasementGroupUsesOriginalScopeAndMemberPostgres(t *testing.T) {
	f := newBasementFlowFixture(t)
	member := f.save("基础组件模板", basementFlowSteps())
	f.post(GroupPrefix+"/save", document{"groupName": "环境基础组件", "groupVersion": "1", "serviceName": "fixture", "microService": "application",
		"amMembers": []document{{"amId": member, "aliaName": "nodes"}}})
	definition := f.post(GroupPrefix+"/query", document{"groupName": "环境基础组件"}).objects("data")[0]
	run := objectField(f.post(GroupPrefix+"/deploy", document{"groupId": definition.string("id"), "jobName": "安装环境角色", "timeout": 120}), "data")
	group := fieldAlias(run, "id", "jobId")
	job := run.objects("groupMembers")[0].string("jobId")
	f.until(func() bool { return len(f.targets) == 2 }, "group did not admit both original hosts")
	if f.order.Action != GroupPrefix+"/deploy" || f.order.ModelJob != job {
		t.Fatal("lost original group scope")
	}
	f.checkClaim(basementFirstHost, true, false)
	f.phases[basementFirstHost] = "healthy"
	f.tick()
	if f.read(modelGroupJobFamily, group).string("status") == "success" || f.reports != 0 {
		t.Fatal("group completed with one pending Agent")
	}
	f.phases[basementSecondHost] = "healthy"
	f.until(func() bool { return f.read(modelGroupJobFamily, group).string("status") == "success" }, "confirmed member did not close its group")
	if f.reports != 1 || f.read(taskFamily, f.task(job, "startStep")).string("status") != "success" {
		t.Fatal("missing completed member and successor")
	}
}
