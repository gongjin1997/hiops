package legacyappmodel

import (
	"strconv"
	"strings"
)

const ecsStepType = "createEcs"

type ECSPlan struct {
	SourceName string `json:"sourceName"`
	Region     string `json:"region,omitempty"`
	Name       string `json:"name"`
	AZ         string `json:"availability_zone,omitempty"`
	ImageRef   string `json:"imageRef,omitempty"`
	RootType   string `json:"volumetype"`
	RootSize   *int   `json:"volumeSize,omitempty"`
	DataType   string `json:"dataVolumesType,omitempty"`
	DataSize   *int   `json:"dataVolumesSize,omitempty"`
	Flavor     string `json:"flavorRef"`
	VPC        string `json:"vpcid,omitempty"`
	Subnet     string `json:"subnetId,omitempty"`
	AdminPass  string `json:"adminPass"`
	Count      int    `json:"count"`
}

type ECSHost struct {
	ID   string `json:"id"`
	Name string `json:"hostName"`
	IP   string `json:"ip"`
}

func (p ECSPlan) hostNames() []string {
	if p.Count < 1 || p.Count > 10 {
		return nil
	}
	if p.Count == 1 {
		return []string{strings.TrimRight(p.Name, "-")}
	}
	names := make([]string, p.Count)
	for i := range names {
		names[i] = p.Name + "00" + strconv.Itoa(i)
	}
	return names
}
