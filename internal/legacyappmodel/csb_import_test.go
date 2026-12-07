package legacyappmodel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestCSBImportEnrichesOnlyMatchingPendingReceipt(t *testing.T) {
	db := modelDB(t)
	const source = "original-app"
	scope := AppDeployESImportScope{App: "fixture-app", SourceApps: []string{source}}
	order := func(id, app string) string {
		return fmt.Sprintf(`{"_index":"op_service_t","_id":%q,"_source":{"id":%q,"appId":%q,"status":"running"}}`+"\n", id, id, app)
	}
	task := func(id, parent, receipt string) string {
		return fmt.Sprintf(`{"_index":"op_service_task_t","_id":%q,"_source":{"taskId":%q,"opsId":%q,"status":"running","taskType":"createEC2","execResult":{"data":%q}}}`+"\n",
			id, id, parent, fmt.Sprintf(`{"success":true,"result":%q,"detail":"private-import-data"}`, receipt))
	}
	importHits := func(input string) (AppDeployESImportResult, error) {
		return ImportAppDeployES(t.Context(), db, scope, strings.NewReader(input))
	}
	initial := order("original-order", source) + task("original-task", "original-order", "provider-number")
	if result, err := importHits(initial); err != nil || result.Imported != 2 {
		t.Fatalf("initial import: %+v %v", result, err)
	}
	var raw []byte
	if err := db.QueryRow("SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id='original-task'", resourceTaskFamily).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	doc, err := decodeDocument(raw)
	if err != nil || doc.string("csbOrderReceipt") != "provider-number" || strings.Contains(string(raw), "private-import-data") {
		t.Fatal("accepted receipt or redaction incorrect")
	}
	// Restore the exact pre-CSB projection and digest created by the earlier
	// release, which kept an empty execResult after dropping its wrapper.
	delete(doc, "csbOrderReceipt")
	delete(doc, "esImportDigest")
	oldProjection, _ := json.Marshal(doc)
	digest := sha256.Sum256(oldProjection)
	doc["esImportDigest"] = hex.EncodeToString(digest[:])
	oldPayload, _ := json.Marshal(doc)
	if _, err := db.Exec("UPDATE liveops_deployment_doc SET payload=$2 WHERE family=$1 AND id='original-task'", resourceTaskFamily, oldPayload); err != nil {
		t.Fatal(err)
	}
	if result, err := importHits(initial); err != nil || result.Enriched != 1 || result.Existing != 1 {
		t.Fatalf("historical receipt enrichment: %+v %v", result, err)
	}
	if result, err := importHits(initial); err != nil || result.Enriched != 0 || result.Existing != 2 {
		t.Fatalf("enrichment retry: %+v %v", result, err)
	}
	for _, conflicting := range []string{
		order("duplicate-order", source) + task("duplicate-task", "duplicate-order", "provider-number"),
		order("duplicate-order", source) + task("original-task", "original-order", "different-provider-number"),
		order("duplicate-order", "unmapped-app") + task("duplicate-task", "duplicate-order", "provider-number"),
	} {
		if result, err := importHits(conflicting); err == nil || result != (AppDeployESImportResult{}) {
			t.Fatalf("conflicting import was accepted: %+v %v", result, err)
		}
		var exists bool
		if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE id='duplicate-order')").Scan(&exists); err != nil || exists {
			t.Fatalf("failed import left an unrelated parent: %v", err)
		}
	}
}

func TestCSBReceiptRequiresExplicitAcceptance(t *testing.T) {
	for _, raw := range []string{
		`{"data":{"result":"number"}}`,
		`{"data":"{\"success\":false,\"result\":\"number\"}"}`,
		`{"data":"{\"success\":true,\"result\":\"number\",\"result\":\"duplicate\"}"}`,
		`{"success":"true","result":"number"}`,
		`{"success":true,"result":{"id":"number"}}`,
		`{"success":true,"result":"number","data":{"success":true,"result":"ambiguous"}}`,
	} {
		if got := csbAcceptedOrder(raw); got != "" {
			t.Fatal("ambiguous archive was interpreted as an accepted order")
		}
	}
}
