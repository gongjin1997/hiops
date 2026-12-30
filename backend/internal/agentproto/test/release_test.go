package agentproto_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"hiops/internal/agentproto"
)

// Keep an independent wire example now that both ends use the same types.
func TestReleaseWireFields(t *testing.T) {
	work := &agentproto.ReleaseWork{
		ReleaseID: "r", TaskID: "t", Attempt: 2, LeaseToken: "lease", LeaseSeconds: 75,
		Application: "search", ArtifactID: "a", Filename: "es.json", SHA256: "package", Size: 27,
		Config: "sample", ConfigSHA256: "config", InstallKey: "item", Cancel: true, Reconcile: true,
	}
	for _, tc := range []struct {
		value any
		want  string
	}{
		{agentproto.ClaimReply{Work: work}, `{"work":{"releaseId":"r","taskId":"t","attempt":2,"leaseToken":"lease","leaseSeconds":75,"application":"search","artifactId":"a","filename":"es.json","sha256":"package","size":27,"config":"sample","configSha256":"config","installKey":"item","cancelRequested":true,"reconcileOnly":true},"pending":null}`},
		{agentproto.ClaimReply{Pending: []string{}}, `{"work":null,"pending":[]}`},
		{agentproto.ReleaseTaskReport{LeaseToken: "lease", Status: "running", Progress: 42, Message: "sample"}, `{"leaseToken":"lease","status":"running","progress":42,"message":"sample"}`},
		{agentproto.ReleaseReportReply{Accepted: true, CancelRequested: true, LeaseSeconds: 75}, `{"accepted":true,"cancelRequested":true,"leaseSeconds":75}`},
	} {
		var got, want any
		data, err := json.Marshal(tc.value)
		if err != nil || json.Unmarshal(data, &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%T changed wire fields: %s, err=%v", tc.value, data, err)
		}
	}
}
