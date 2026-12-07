package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

const modelEC2Executor = "model-ec2"
const modelEC2Plugin = "local-model-ec2"
const modelEC2OnlyPrefix = "model-ec2:"
const modelEC2Unconfirmed = "ec2Unconfirmed"
const modelEC2PollDelay = 5 * time.Second

func modelEC2Kind(kind string) bool { return kind == "createHedsEC2" || kind == "newCreateHedsEC2" }

type runtimeModelEC2Step struct {
	Spec        document `json:"spec"`
	ReceiptID   string   `json:"receiptId,omitempty"`
	ProfileHash string   `json:"profileHash,omitempty"`
	OutParam    string   `json:"outParam,omitempty"`
	NoMinion    bool     `json:"noMinion,omitempty"`
	IsE4x       bool     `json:"isE4x,omitempty"`
	SentAttempt string   `json:"sentAttempt,omitempty"`
}

type pendingModelEC2 struct {
	StepType       string `json:"stepType"`
	ReceiptID      string `json:"receiptId"`
	Operation      string `json:"operation"`
	profile        document
	accountVersion string
}

func modelEC2ProfileHash(row document) string {
	immutable := document{}
	for _, k := range []string{"id", "taskId", "modelJobId", "appId", "createdBy", "cloudAccountId", "enterprise", "account", "accountName", "appid", "projectId", "extendParam", "modeType", "subscribeId", "subSubscribeId", "modelBinding"} {
		immutable[k] = row[k]
	}
	for _, pair := range ec2FieldMapping {
		immutable[pair.document] = row[pair.document]
	}
	raw, _ := json.Marshal(immutable)
	return csbStackHash(string(raw))
}

func modelEC2AccountVersion(row document) string {
	raw, _ := json.Marshal([]any{row["id"], row["appId"], row["enterprise"], row["project"], row["account"], row["sealedSecret"], row["useCommission"], row["commissionRole"], row["credentialMode"]})
	return csbStackHash(string(raw))
}

func (s service) reserveModelEC2(ctx context.Context, tx *sql.Tx, app, id string, job, run document, work runtimeWork, step *runtimeModelEC2Step, now time.Time) (document, error) {
	input, err := s.resolveModelEC2Step(ctx, tx, app, job, run, work, step.Spec)
	if err != nil {
		return nil, err
	}
	request := input.Compute
	request["taskId"], request["taskName"] = id, "appDeploy_"+work.jobID
	request["subscribe_id"], request["sub_subscribe_id"] = job["subscribeId"], job["subSubscribeId"]
	shape, _, err := prepareEC2Shape(ctx, tx, app, request)
	if err != nil {
		return nil, err
	}
	key := csbStackHash(strings.Join([]string{"model-ec2-v1", s.parameterEnvironment, app, work.jobID, id}, "\x00"))
	stamp := now.Format(timeFormat)
	shape["id"], shape["modelJobId"], shape["modelBinding"] = key, work.jobID, work.modelEC2Binding
	shape["createdBy"], shape["lastUpdatedBy"], shape["userId"] = work.actor, work.actor, work.actor
	shape["createdDate"], shape["lastUpdatedDate"], shape["executor"] = stamp, stamp, modelEC2Executor
	shape["status"], shape["providerPhase"], shape["report"] = "start", "queued", "false"
	shape["ec2List"] = []document{}
	raw, err := json.Marshal(shape)
	if err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3) ON CONFLICT(family,id) DO NOTHING`, ec2TaskFamily, key, raw)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return nil, modelError("云主机步骤受理记录已存在或来源不一致")
	}
	step.ReceiptID, step.ProfileHash, step.OutParam, step.NoMinion, step.IsE4x = key, modelEC2ProfileHash(shape), input.OutParam, input.NoMinion, input.IsE4x
	work.modelEC2Steps[id] = *step
	if err = s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
		return nil, err
	}
	return shape, nil
}

func readModelEC2Receipt(ctx context.Context, tx *sql.Tx, work runtimeWork, task string, step runtimeModelEC2Step) (document, error) {
	row, err := findDocument(ctx, tx, ec2TaskFamily, step.ReceiptID, "id", work.appID, false)
	if err != nil {
		return nil, err
	}
	if row.string("executor") != modelEC2Executor || row.string("modelJobId") != work.jobID || row.string("taskId") != task ||
		row.string("createdBy") != work.actor || row.string("modelBinding") != work.modelEC2Binding || modelEC2ProfileHash(row) != step.ProfileHash {
		return nil, modelError("云主机回执与受理时的作业不一致")
	}
	return row, nil
}

// A batch may legitimately share a job ID. Both that ID and every instance ID
// belong to the same accepted model request; separate jobs must not adopt them.
func claimModelComputeIDs(ctx context.Context, tx *sql.Tx, site *ModelEC2Provider, environment string, work runtimeWork, step runtimeModelEC2Step, task string, profile document, items []document) (bool, error) {
	if len(items) == 0 {
		return false, nil
	}
	namespace := strings.Join([]string{"model-ec2-cloud-v1", site.cloud.endpoint, profile.string("appid"), profile.string("account")}, "\x00")
	owner := csbStackHash(strings.Join([]string{environment, work.appID, work.jobID, task, step.ReceiptID, step.SentAttempt}, "\x00"))
	var keys []string
	for _, item := range items {
		for _, field := range []string{"id", "job_id"} {
			id := item.string(field)
			if !validHistoricalEC2ID(id) {
				return false, nil
			}
			keys = append(keys, csbStackHash(namespace+"\x00"+field+"\x00"+id))
		}
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	// An inconsistent batch cannot reserve its other IDs. Preserve the prior
	// owner and roll back only this tentative set when a conflict is found.
	if _, err := tx.ExecContext(ctx, "SAVEPOINT model_ec2_identity_claim"); err != nil {
		return false, err
	}
	r, err := tx.ExecContext(ctx, `INSERT INTO liveops_elb_resource_owner(resource_key,owner_key)
 SELECT k,$2 FROM unnest($1::text[]) AS k ORDER BY k
 ON CONFLICT(resource_key) DO UPDATE SET owner_key=EXCLUDED.owner_key
 WHERE liveops_elb_resource_owner.owner_key=EXCLUDED.owner_key`, pq.Array(keys), owner)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return false, err
	}
	owned := int(n) == len(keys)
	if !owned {
		if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT model_ec2_identity_claim"); err != nil {
			return false, err
		}
	}
	_, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT model_ec2_identity_claim")
	return owned, err
}

type modelComputeResult struct {
	state              string
	instances          []document
	nodes              []resourceAgentNode
	masterID, masterIP string
}

// Check identifiers when supplied at any of the original Runtime envelope
// levels. The fixed site, token, and request headers establish the scope for
// providers that omit these optional echoes.
func modelEC2ReplyMatches(reply, profile document, job, instance string) bool {
	check := func(row document) bool {
		for k, w := range map[string]string{"appid": profile.string("appid"), "appId": profile.string("appid"), "projectId": profile.string("projectId"), "project_id": profile.string("projectId"), "account": profile.string("account")} {
			if _, ok := row[k]; ok && row.string(k) != w {
				return false
			}
		}
		if job != "" {
			for _, k := range []string{"job_id", "jobId", "jobid"} {
				if _, ok := row[k]; ok && row.string(k) != job {
					return false
				}
			}
		}
		if instance != "" {
			for _, k := range []string{"id", "instanceId", "instance_id"} {
				if _, ok := row[k]; ok && row.string(k) != instance {
					return false
				}
			}
		}
		return true
	}
	data := objectField(reply, "data")
	inner := objectField(data, "data")
	return check(reply) && check(objectField(reply, "attributes")) && check(data) && check(inner) && check(objectField(inner, "attributes")) && check(objectField(data, "attributes"))
}

func (c *CloudRuntime) submitModelEC2(ctx context.Context, row document, token string) modelComputeResult {
	reply, err := c.computeRuntimeRequest(ctx, row, token, c.catalog.EC2CreateKey, ec2ApplicationBody(row), nil)
	z := modelComputeResult{state: "unconfirmed"}
	if err != nil {
		var denied ec2ProviderRejection
		if errors.As(err, &denied) {
			z.state = "rejected"
		}
		return z
	}
	if !modelEC2ReplyMatches(reply, row, "", "") {
		return z
	}
	data := objectField(reply, "data")
	if data == nil {
		data = reply
	}
	rows := data.objects("data")
	if code := reply.string("code"); code != "200" {
		if len(rows) == 0 && (code == "201" || code == "400" || code == "401" || code == "403" || code == "422") {
			z.state = "rejected"
		}
		return z
	}
	if len(rows) > 100 {
		return z
	}
	seen := map[string]bool{}
	for _, v := range rows {
		id := v.string("id")
		job := objectField(v, "attributes").string("job_id")
		if !validHistoricalEC2ID(id) || !validHistoricalEC2ID(job) || seen[id] || !modelEC2ReplyMatches(v, row, job, id) {
			continue
		}
		seen[id] = true
		z.instances = append(z.instances, document{"id": id, "job_id": job, "status": "create", "security_area": row["securityArea"]})
	}
	n, _ := strconv.Atoi(row.string("number"))
	if len(z.instances) > 0 {
		z.state = "partial"
		if len(z.instances) == n && len(rows) == n {
			z.state = "provision"
		}
	}
	return z
}

func modelEC2JobIDMatches(response document, job string) bool {
	data := objectField(response, "data")
	for _, level := range []document{response, data, objectField(data, "data")} {
		if value, ok := level["id"]; ok && value != nil && level.string("id") != job {
			return false
		}
	}
	return true
}

func (c *CloudRuntime) pollModelEC2(ctx context.Context, row document, token string) modelComputeResult {
	instances, _ := cloudELBObjects(row["ec2List"])
	state := "ready"
	for _, v := range instances {
		if v.string("providerPhase") == "ready" {
			continue
		}
		if v.string("providerPhase") == "fail" {
			state = "failed"
			continue
		}
		id, job := v.string("id"), v.string("job_id")
		if !validHistoricalEC2ID(id) || !validHistoricalEC2ID(job) {
			return modelComputeResult{state: "unconfirmed"}
		}
		if v.string("providerStatus") != "3" {
			res, err := c.computeRuntimeRequest(ctx, row, token, c.catalog.EC2JobKey, document{}, map[string]string{"jobid": job})
			if !modelEC2ReplyMatches(res, row, job, "") || !modelEC2JobIDMatches(res, job) {
				if state == "ready" {
					state = "poll"
				}
				continue
			}
			status := readCloudComputeAttributes(res, err).string("status")
			if status == "4" {
				v["providerStatus"], v["providerPhase"], v["status"] = "4", "fail", "fail"
				state = "failed"
				continue
			}
			if status != "3" {
				if status != "" {
					v["providerStatus"] = status
				}
				if state == "ready" {
					state = "poll"
				}
				continue
			}
			v["providerStatus"] = "3"
		}
		res, err := c.computeRuntimeRequest(ctx, row, token, c.catalog.EC2DetailKey, document{}, map[string]string{"instance-id": id})
		attrs := readCloudComputeAttributes(res, err)
		name := attrs.string("name")
		ip, valid := elbCreateBackendAddress(attrs.string("ip_address"))
		if !modelEC2ReplyMatches(res, row, job, id) || !cloudELBName.MatchString(name) || !valid {
			if state == "ready" {
				state = "poll"
			}
			continue
		}
		v["host_name"], v["ip_address"], v["status"], v["providerPhase"] = name, ip, attrs.string("status"), "ready"
	}
	return modelComputeResult{state: state, instances: instances}
}
