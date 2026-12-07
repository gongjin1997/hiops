package legacyappmodel

import (
	"regexp"
	"unicode/utf16"
)

const eksStepType = "createEKS"
const eksHeaderOutput = "EKSRequestHeader"

// The original DTO validates the declared output at template save time.
// The query consumer publishes the selected cluster ID under this exact name.
var eksOutputName = regexp.MustCompile(`^[一-龥0-9A-Za-z._-]+$`)

func validateEKSOutput(point document) error {
	name := point.string("outParam")
	if !eksOutputName.MatchString(name) || len(utf16.Encode([]rune(name))) > 64 {
		return modelError("集群输出参数必填，最长 64 个字符，可用中文、英文字母、数字、点、下划线和短横线")
	}
	return nil
}

// Values observed after the archived template factory and DTO conversion.
// A getter-backed default can survive even an explicit conflicting raw field.
var eksTemplateFields = [...]struct {
	key, expression string
}{
	{"appid", "${appid}"},
	{"enterpriseid", "${enterpriseid}"},
	{"accountid", "${accountid}"},
	{"benifitAppid", "${benifitprojectid}"},
	{"category", "${category}"},
	{"clusterName", "${cluster_name}"},
	{"clusterDesc", "${cluster_desc}"},
	{"clusterType", "${cluster_type}"},
	{"envCode", "${env_code}"},
	{"regionCode", "${region_code}"},
	{"azCode", "${az_code}"},
	{"securityAreaCode", "${security_area_code}"},
	{"isSupportStorage", "${isSupportStorage}"},
	{"buyNum", "${buy_num}"},
	{"flavorName", "${flavor_name}"},
	{"flavor", "${flavor}"},
	{"bizTypeCode", "${biz_type_code}"},
	{"rootVolumeType", "${rootVolumeType}"},
	{"dataVolumeType", "${dataVolumeType}"},
	{"mode", "${mode}"},
	{"networkType", "${network_type}"},
	{"kubeProxyMode", "${kubeProxyMode}"},
	{"cpuManagerPolicy", "${cpuManagerPolicy}"},
	{"createdBy", "${created_by}"},
}

// eksTemplatePlan is shared by editor discovery and the execution snapshot.
func eksTemplatePlan() EKSPlan {
	plan := make(EKSPlan, len(eksTemplateFields))
	for _, f := range eksTemplateFields {
		plan[f.key] = f.expression
	}
	return plan
}

func eksTemplateParameterFields(point document) document {
	if point.string("stepType") != eksStepType {
		return point
	}
	view := document{}
	for _, k := range []string{"stepName", "stepType", "disable", "hostInfos", "outParam"} {
		if v, ok := point[k]; ok {
			view[k] = v
		}
	}
	for k, v := range eksTemplatePlan() {
		view[k] = v
	}
	return view
}
