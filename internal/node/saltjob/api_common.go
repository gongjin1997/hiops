package saltjob

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node/salt"
	"hiops/internal/store"
)

const originalSaltAPI = httpx.LegacyPrefix + "/opsSalt/api/salt"

type originalAgentAPI struct {
	server *Service
	key    [32]byte
	salt   *salt.SaltBackend
}

type agentTarget struct {
	ID, Name, Address string
	Enabled, Online   bool
}

type saltActionInput struct {
	Type            string            `json:"type"`
	Client          string            `json:"client"`
	Function        string            `json:"fun"`
	Targets         json.RawMessage   `json:"tgt"`
	TargetIPs       []json.RawMessage `json:"targetIps"`
	Args            []string          `json:"arg"`
	Token           string            `json:"token"`
	JID             string            `json:"jid"`
	Src             string            `json:"src,omitempty"`
	SrcFileName     string            `json:"srcFileName,omitempty"`
	TgtFileName     string            `json:"tgtFileName,omitempty"`
	ExprForm        string            `json:"expr_form"`
	TargetType      string            `json:"tgt_type"`
	ExpectedBinding *string           `json:"expectedBindingVersion"`
	ExpectedRule    *string           `json:"expectedRuleVersion"`
	VerifyOnly      bool              `json:"verifyOnly,omitempty"`
}

func ResolveOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (agentTarget, error) {
	node, err := LookupOriginalAgent(r, tx, project, target)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !node.Enabled {
		return agentTarget{}, &httpx.ReleaseError{Status: 404, Message: "当前环境未登记此可用节点"}
	}
	return node, err
}

func LookupOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (agentTarget, error) {
	if !ValidSaltSelector(target) {
		return agentTarget{}, &httpx.ReleaseError{Status: 422, Message: "节点必须是确切登记编号、主机名或地址"}
	}
	rows, err := tx.QueryContext(r.Context(), `SELECT id,name,coalesce(address,''),disabled_at IS NULL,
 coalesce(last_seen>clock_timestamp()-`+agentproto.OnlineWindowSQL+`,false) FROM node_agents
 WHERE project_id=$1 AND (id=$2 OR name=$2 OR address=$2) ORDER BY id LIMIT 2 FOR SHARE`, project, target)
	if err != nil {
		return agentTarget{}, err
	}
	defer rows.Close()
	var found agentTarget
	for rows.Next() {
		var item agentTarget
		if err := rows.Scan(&item.ID, &item.Name, &item.Address, &item.Enabled, &item.Online); err != nil {
			return agentTarget{}, err
		}
		if found.ID != "" {
			return agentTarget{}, &httpx.ReleaseError{Status: 409, Message: "节点绑定不唯一"}
		}
		found = item
	}
	if err := rows.Err(); err != nil {
		return agentTarget{}, err
	}
	if found.ID == "" {
		return found, sql.ErrNoRows
	}
	return found, nil
}

func OriginalAgentRequest(w http.ResponseWriter, r *http.Request, value any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		OriginalAgentResult(w, 422, nil, "请求字段无效或包含未登记的参数")
		return false
	}
	return true
}

func OriginalAgentEnvelope(status int, data any, message string) httpx.PortalInput {
	code := "200"
	if status != 200 {
		code = "201"
	}
	return httpx.PortalInput{"status": code, "code": code, "msg": message, "data": data}
}

func OriginalAgentResult(w http.ResponseWriter, status int, data any, message string) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, status, OriginalAgentEnvelope(status, data, message))
}

func OriginalAgentFailure(w http.ResponseWriter, err error) {
	var problem *httpx.ReleaseError
	if errors.As(err, &problem) {
		OriginalAgentResult(w, problem.Status, nil, problem.Message)
		return
	}
	httpx.InternalError(w, err)
}

func OriginalSaltTargets(raw json.RawMessage) ([]string, error) {
	var values []string
	if json.Unmarshal(raw, &values) != nil {
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return nil, &httpx.ReleaseError{Status: 422, Message: "节点集合格式无效"}
		}
		values = []string{value}
	}
	if len(values) == 0 || len(values) > 32 {
		return nil, &httpx.ReleaseError{Status: 422, Message: "节点集合数量无效"}
	}
	seen := map[string]bool{}
	for _, id := range values {
		if id == "" || seen[id] {
			return nil, &httpx.ReleaseError{Status: 422, Message: "节点为空或重复"}
		}
		seen[id] = true
	}
	return values, nil
}

func (a originalAgentAPI) SaltProof(r *http.Request, expires int64, encoded string) string {
	cookie, err := r.Cookie(httpx.SessionCookieName)
	if err != nil || cookie.Value == "" {
		return ""
	}
	text := fmt.Sprintf("%d\n%s\n%s\n%s\n%s", expires, r.PathValue("project"), r.Header.Get("userid"), store.TokenDigest(cookie.Value), encoded)
	mac := hmac.New(sha256.New, a.key[:])
	_, _ = io.WriteString(mac, text)
	return strconv.FormatInt(expires, 10) + "." + encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a originalAgentAPI) SaltTokenTargets(r *http.Request, token string) (saltScope, bool) {
	var scope saltScope
	if len(token) > 16<<10 {
		return scope, false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return scope, false
	}
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	now := time.Now().Unix()
	if err != nil || expires <= now || expires > now+120 ||
		!hmac.Equal([]byte(token), []byte(a.SaltProof(r, expires, parts[1]))) {
		return scope, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(raw) == 0 {
		return scope, false
	}
	switch raw[0] {
	case '[':
		err = json.Unmarshal(raw, &scope.Native)
	case '{':
		err = json.Unmarshal(raw, &scope)
	default:
		return scope, false
	}
	return scope, err == nil && len(scope.Native)+len(scope.External) <= salt.MaxSaltTargets
}

func (a originalAgentAPI) OriginalAgentTx(r *http.Request) (*sql.Tx, error) {
	tx, err := a.server.controlDB().BeginTx(r.Context(), nil)
	if err != nil {
		return nil, err
	}
	if _, err = iam.LockProjectSession(r, tx, r.Header.Get("userid"), r.PathValue("project"), "operator"); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}
