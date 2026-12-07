package legacyappmodel

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAppModelSavedFlavorCatalog(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	// Persist a normal, usable source template through the original route.
	template := `{"templateName":"规格验收","enterprise":"tenant","appid":"cloud-app","projectId":"project","account":"connector",
		"bizType":"compute","region":"region-a","availabilityZone":"zone-a","flavorType":"performance","flavorTypeName":"性能型","flavor":"4c8g","flavorName":"4 核 8 GiB","vcpus":4,"ram":8192,"imageId":"image-a"}`
	call("POST", EC2Prefix+"/save", "owner", template, "200")
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('dp_ec2template','other-region','{"createdAppid":"owner","appid":"cloud-app","account":"connector","bizType":"compute","region":"region-b","availabilityZone":"zone-a","flavorType":"other-location","flavor":"8c8g"}'),
('dp_ec2template','other-account','{"createdAppid":"owner","appid":"cloud-app","account":"another","bizType":"compute","region":"region-a","availabilityZone":"zone-a","flavorType":"other-account","flavor":"8c8g"}'),
('dp_ec2template','other-project','{"createdAppid":"owner","appid":"cloud-app","projectId":"another-project","account":"connector","bizType":"compute","region":"region-a","availabilityZone":"zone-a","flavorType":"other-project","flavor":"8c8g"}'),
('dp_ec2template','foreign','{"createdAppid":"outside","appid":"cloud-app","account":"connector","bizType":"compute","region":"region-a","availabilityZone":"zone-a","flavorType":"foreign","flavor":"2c4g"}');`); err != nil {
		t.Fatal(err)
	}
	const backing = `"bizTypeCode":"compute","regionCode":"region-a","azCode":"zone-a","account":"connector","appId":"cloud-app","projectId":"project"`
	types := EC2Prefix + "/flavorTypes"
	flavors := EC2Prefix + "/flavors"
	if got := call("POST", types, "owner", `{}`, "200").objects("data"); len(got) != 0 {
		t.Fatal(got)
	}
	if got := call("POST", types, "owner", "{"+backing+"}", "200").objects("data"); len(got) != 1 || got[0].string("flavorTypeCode") != "performance" || got[0].string("label") != "性能型" {
		t.Fatal(got)
	}
	if got := call("POST", flavors, "owner", "{"+backing+`,"flavorTypeCode":"performance"}`, "200").objects("data"); len(got) != 1 || got[0].string("flavorCode") != "4c8g" || got[0].string("flavorName") != "4 核 8 GiB" || got[0].string("vcpus") != "4" {
		t.Fatal(got)
	}
	if got := call("POST", flavors, "owner", "{"+backing+`,"flavorTypeCode":"foreign"}`, "200").objects("data"); len(got) != 0 {
		t.Fatal(got)
	}
	if !IsRead(httptest.NewRequest("POST", types, nil)) || !IsRead(httptest.NewRequest("POST", flavors, nil)) {
		t.Fatal("selectors must be available to authorized viewers")
	}
}
