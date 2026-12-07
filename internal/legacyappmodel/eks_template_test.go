package legacyappmodel

import (
	"strings"
	"testing"
)

func TestEKSTemplateOutputValidation(t *testing.T) {
	for _, ok := range []string{"cluster.id", "集群_1-A", strings.Repeat("界", 64)} {
		if err := validateStep(document{"stepType": eksStepType, "outParam": ok}); err != nil {
			t.Errorf("valid cluster output %q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", " ", "a/b", "cluster id", "a:1", "絵🌱", strings.Repeat("a", 65)} {
		if err := validateStep(document{"stepType": eksStepType, "outParam": bad}); err == nil {
			t.Errorf("invalid cluster output %q accepted", bad)
		}
	}
}
func TestEKSTemplateSaveEndpointPostgres(t *testing.T) {
	f := newCatalogFlow(t)
	step := document{"stepType": eksStepType, "stepName": "创建集群", "outParam": "集群A"}
	valid := f.model("集群声明", []document{step})
	if valid == "" {
		t.Fatal("valid source template not saved")
	}
	step["outParam"] = "invalid/name"
	f.post(Prefix+"/save", "owner", document{"amName": "无效声明", "amVersion": "1", "amType": "app", "share": "N", "steps": []document{step}}, "201")
}

func TestEKSTemplateDefaultParametersAndSuccessor(t *testing.T) {
	point := document{"stepType": eksStepType, "stepName": "集群", "outParam": "新集群", "unknownField": "${unrelated}", "hostInfos": "${nodes}"}
	plan := eksTemplatePlan()
	if plan["appid"] != "${appid}" {
		t.Fatal("archived DTO default differs for appid")
	}
	if plan["enterpriseid"] != "${enterpriseid}" {
		t.Fatal("archived DTO default differs for enterpriseid")
	}
	if plan["accountid"] != "${accountid}" {
		t.Fatal("archived DTO default differs for accountid")
	}
	if plan["benifitAppid"] != "${benifitprojectid}" {
		t.Fatal("archived DTO default differs for benifitAppid")
	}
	if plan["category"] != "${category}" {
		t.Fatal("archived DTO default differs for category")
	}
	if plan["clusterName"] != "${cluster_name}" {
		t.Fatal("archived DTO default differs for clusterName")
	}
	if plan["clusterDesc"] != "${cluster_desc}" {
		t.Fatal("archived DTO default differs for clusterDesc")
	}
	if plan["clusterType"] != "${cluster_type}" {
		t.Fatal("archived DTO default differs for clusterType")
	}
	if plan["envCode"] != "${env_code}" {
		t.Fatal("archived DTO default differs for envCode")
	}
	if plan["regionCode"] != "${region_code}" {
		t.Fatal("archived DTO default differs for regionCode")
	}
	if plan["azCode"] != "${az_code}" {
		t.Fatal("archived DTO default differs for azCode")
	}
	if plan["securityAreaCode"] != "${security_area_code}" {
		t.Fatal("archived DTO default differs for securityAreaCode")
	}
	if plan["isSupportStorage"] != "${isSupportStorage}" {
		t.Fatal("archived DTO default differs for isSupportStorage")
	}
	if plan["buyNum"] != "${buy_num}" {
		t.Fatal("archived DTO default differs for buyNum")
	}
	if plan["flavorName"] != "${flavor_name}" {
		t.Fatal("archived DTO default differs for flavorName")
	}
	if plan["flavor"] != "${flavor}" {
		t.Fatal("archived DTO default differs for flavor")
	}
	if plan["bizTypeCode"] != "${biz_type_code}" {
		t.Fatal("archived DTO default differs for bizTypeCode")
	}
	if plan["rootVolumeType"] != "${rootVolumeType}" {
		t.Fatal("archived DTO default differs for rootVolumeType")
	}
	if plan["dataVolumeType"] != "${dataVolumeType}" {
		t.Fatal("archived DTO default differs for dataVolumeType")
	}
	if plan["mode"] != "${mode}" {
		t.Fatal("archived DTO default differs for mode")
	}
	if plan["networkType"] != "${network_type}" {
		t.Fatal("archived DTO default differs for networkType")
	}
	if plan["kubeProxyMode"] != "${kubeProxyMode}" {
		t.Fatal("archived DTO default differs for kubeProxyMode")
	}
	if plan["cpuManagerPolicy"] != "${cpuManagerPolicy}" {
		t.Fatal("archived DTO default differs for cpuManagerPolicy")
	}
	if plan["createdBy"] != "${created_by}" {
		t.Fatal("archived DTO default differs for createdBy")
	}
	tail := document{"stepType": componentStepType, "stepName": "组件", "clusterId": "${新集群}", "imageName": "${image}"}
	consumer := document{"stepType": "sleepStep", "stepName": "读取", "skip": "${EKSRequestHeader}"}
	params, _ := deriveParameters([]document{point, tail, consumer})
	seen := map[string]string{}
	for _, p := range params {
		seen[p.string("name")] = p.string("type")
	}
	for _, n := range []string{"appid", "enterpriseid", "accountid", "benifitprojectid", "category", "cluster_name", "cluster_desc", "cluster_type", "env_code", "region_code", "az_code", "security_area_code", "isSupportStorage", "buy_num", "flavor_name", "flavor", "biz_type_code", "rootVolumeType", "dataVolumeType", "mode", "network_type", "kubeProxyMode", "cpuManagerPolicy", "created_by"} {
		if seen[n] != "string" {
			t.Fatalf("missing declared parameter %s: %v", n, seen)
		}
	}
	if seen["nodes"] != "hosts" || seen["image"] != "string" || seen["unrelated"] != "" || seen[eksHeaderOutput] != "" {
		t.Fatalf("wrong cluster graph inputs: %v", seen)
	}
	point["disable"] = true
	params, _ = deriveParameters([]document{point, consumer})
	if len(params) != 1 || params[0].string("name") != eksHeaderOutput {
		t.Fatal("a disabled producer masked the actual successor input", params)
	}
}

func TestEKSTemplateArchivedReadOnlyFields(t *testing.T) {
	point := document{"stepType": eksStepType}
	for _, k := range []string{"appid", "enterpriseid", "accountid", "benifitAppid", "category", "clusterName", "clusterDesc", "clusterType", "envCode", "regionCode", "azCode", "securityAreaCode", "isSupportStorage", "buyNum", "flavorName", "flavor", "bizTypeCode", "rootVolumeType", "dataVolumeType", "mode", "networkType", "kubeProxyMode", "cpuManagerPolicy", "createdBy"} {
		point[k] = "injected"
	}
	plan := eksTemplateParameterFields(point)
	for _, k := range []string{"appid", "enterpriseid", "accountid", "benifitAppid", "category", "clusterName", "clusterDesc", "clusterType", "envCode", "regionCode", "azCode", "securityAreaCode", "isSupportStorage", "buyNum", "flavorName", "flavor", "bizTypeCode", "rootVolumeType", "dataVolumeType", "mode", "networkType", "kubeProxyMode", "cpuManagerPolicy", "createdBy"} {
		if plan[k] == "injected" {
			t.Fatal("unrecognized DTO override", k)
		}
	}
}
