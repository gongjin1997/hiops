package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/software"
	"hiops/internal/store"
)

const foundationCloudDragonPath = httpx.LegacyPrefix + "/foundation/api/file/downLoadFileByCloudDragon"
const cloudDragonTimestamp = "2006-01-02 15:04:05"
const cloudDragonMaxArtifact = (1 << 30) - 1

var cloudDragonIdentifier = regexp.MustCompile("^[A-Za-z0-9_.-]{1,255}$")

type cloudDragonScope struct {
	Environment string `json:"environment"`
	AppID       string `json:"appId"`
	Repo        string `json:"repoName"`
}

type foundationCloudDragon struct {
	catalog, tokenURL, signatureBase              *url.URL
	account, credential, enterprise, cloudProject string
	signatureToken, trustFile, openssl            string
	obsMode                                       string
	heds                                          bool
	scopes                                        []cloudDragonScope
	client                                        *http.Client
}

type cloudDragonRecord map[string]any

func (s *Server) registerFoundationCloudDragon(mux *http.ServeMux) {
	provider := foundationCloudDragonFromEnv()
	handler := s.legacyAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.foundationCloudDragon(w, r, provider)
	}))
	mux.Handle("POST "+foundationCloudDragonPath, handler)
	mux.Handle("POST "+foundationCloudDragonPath+"/{$}", handler)
}

func foundationCloudDragonFromEnv() *foundationCloudDragon {
	return nil
}

func foundationCloudDragonFromGetter(get func(string) string) *foundationCloudDragon {
	catalog, token := cloudDragonEndpoint(get("CATALOG_URL")), cloudDragonEndpoint(get("TOKEN_URL"))
	if catalog == nil || token == nil || get("ACCOUNT") == "" || get("CREDENTIAL") == "" {
		return nil
	}
	var scopes []cloudDragonScope
	scopeJSON := get("SCOPES")
	if len(scopeJSON) > 64<<10 || json.Unmarshal([]byte(scopeJSON), &scopes) != nil || len(scopes) == 0 || len(scopes) > 128 {
		return nil
	}
	for _, s := range scopes {
		if !validCloudDragonID(s.Environment) || !validCloudDragonID(s.AppID) || !validCloudDragonID(s.Repo) {
			return nil
		}
	}
	p := &foundationCloudDragon{
		catalog: catalog, tokenURL: token, signatureBase: cloudDragonEndpoint(get("SIGNATURE_BASE")),
		account: get("ACCOUNT"), credential: get("CREDENTIAL"), enterprise: get("ENTERPRISE"), cloudProject: get("PROJECT"),
		signatureToken: get("SIGNATURE_TOKEN"), trustFile: get("CMS_TRUST_FILE"), openssl: get("OPENSSL"),
		obsMode: strings.ToLower(strings.TrimSpace(get("OBS_ENABLED"))),
		heds:    strings.EqualFold(get("MODE"), "heds"), scopes: scopes,
		client: &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	if p.heds && (p.enterprise == "" || p.cloudProject == "") {
		return nil
	}
	if p.obsMode != "" && p.obsMode != "true" && p.obsMode != "false" {
		return nil
	}
	if p.openssl == "" {
		p.openssl, _ = exec.LookPath("openssl")
	}
	return p
}

func cloudDragonEndpoint(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.Opaque != "" || u.Fragment != "" || u.RawQuery != "" {
		return nil
	}
	return u
}

func (s *Server) foundationCloudDragon(w http.ResponseWriter, r *http.Request, provider *foundationCloudDragon) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	data, err := s.runFoundationCloudDragon(w, r, provider)
	if err != nil {
		data = cloudDragonRecord{"code": "201", "msg": err.Error()}
	}
	_ = json.NewEncoder(w).Encode(data)
}

func (s *Server) runFoundationCloudDragon(w http.ResponseWriter, r *http.Request, p *foundationCloudDragon) (cloudDragonRecord, error) {
	reader := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	reader.UseNumber()
	var in cloudDragonRecord
	if err := reader.Decode(&in); err != nil || in == nil || reader.Decode(new(any)) != io.EOF {
		return nil, errors.New("请求内容须为 JSON 对象")
	}
	mode := strings.ToLower(cloudDragonText(in, "operationType"))
	switch mode {
	case "query", "download", "lable":
	default:
		return nil, errors.New("operationType 须为 query、downLoad 或 Lable")
	}
	if p == nil {
		return nil, errors.New("当前环境未配置 CloudDragon 提供方")
	}
	app, actor := r.Header.Get("appid"), r.Header.Get("userid")
	environment := r.PathValue("project")
	if !validCloudDragonID(app) || !validCloudDragonID(actor) {
		return nil, errors.New("缺少当前环境的应用或操作身份")
	}
	for _, key := range []string{"appid", "appId"} {
		if own := cloudDragonText(in, key); own != "" && own != app {
			return nil, errors.New("CloudDragon 请求与当前应用不一致")
		}
	}
	repo, err := p.resolveRepo(environment, app, cloudDragonText(in, "repoName"), mode == "query")
	if err != nil {
		return nil, err
	}
	switch mode {
	case "query":
		page, size, err := cloudDragonPages(in)
		if err != nil {
			return nil, err
		}
		token, err := p.issueCloudDragonToken(r.Context())
		if err != nil {
			return nil, err
		}
		items, err := p.cloudDragonCatalog(r.Context(), repo, token, in)
		if err != nil {
			return nil, err
		}
		begin := min((page-1)*size, len(items))
		end := min(begin+size, len(items))
		return cloudDragonRecord{"code": "200", "data": items[begin:end], "count": len(items)}, nil
	case "lable":
		if err := validateCloudDragonLabel(in, app); err != nil {
			return nil, err
		}
		// The published handler validates this branch and obtains SOA authorization.
		if _, err := p.issueCloudDragonToken(r.Context()); err != nil {
			return nil, err
		}
		return cloudDragonRecord{"code": "200"}, nil
	default:
		data, err := s.importCloudDragonArtifact(r.Context(), p, app, actor, repo, in)
		if err != nil {
			return nil, err
		}
		s.recordLegacyAudit(r, "legacy.foundation.clouddragon.download", cloudDragonText(data, "id"))
		return cloudDragonRecord{"code": "200", "data": data}, nil
	}
}

func (p *foundationCloudDragon) resolveRepo(environment, app, repo string, required bool) (string, error) {
	if required && repo == "" {
		return "", errors.New("请求参数 repoName 不能为空")
	}
	var selected string
	for _, scope := range p.scopes {
		if scope.Environment != environment || scope.AppID != app || repo != "" && scope.Repo != repo {
			continue
		}
		if selected != "" && selected != scope.Repo {
			return "", errors.New("请指定当前环境已登记的 CloudDragon 仓库")
		}
		selected = scope.Repo
	}
	if selected == "" {
		return "", errors.New("当前环境未登记此 CloudDragon 仓库")
	}
	return selected, nil
}

func validCloudDragonID(value string) bool {
	return cloudDragonIdentifier.MatchString(value) && value != "." && value != ".."
}

func cloudDragonText(in cloudDragonRecord, key string) string {
	switch value := in[key].(type) {
	case string:
		return value
	case json.Number:
		return string(value)
	}
	return ""
}

func cloudDragonPages(in cloudDragonRecord) (page, size int, err error) {
	page, size = 1, 10
	if raw := cloudDragonText(in, "pageNo"); raw != "" {
		page, err = strconv.Atoi(raw)
		if err != nil || page < 1 || page > 100000 {
			return 0, 0, errors.New("CloudDragon 页码无效")
		}
	}
	if raw := cloudDragonText(in, "pageSize"); raw != "" {
		size, err = strconv.Atoi(raw)
		if err != nil || size < 1 || size > 100 {
			return 0, 0, errors.New("CloudDragon 每页记录数无效")
		}
	}
	return page, size, nil
}

func validateCloudDragonLabel(in cloudDragonRecord, app string) error {
	if !validCloudDragonID(cloudDragonText(in, "packageID")) || !validCloudDragonID(cloudDragonText(in, "changeno")) ||
		cloudDragonText(in, "appid") != app || strings.TrimSpace(cloudDragonText(in, "userId")) == "" {
		return errors.New("Lable 缺少原制品、变更单、用户或应用参数")
	}
	start, first := time.Parse(cloudDragonTimestamp, cloudDragonText(in, "starttime"))
	end, second := time.Parse(cloudDragonTimestamp, cloudDragonText(in, "endtime"))
	if first != nil || second != nil || end.Before(start) {
		return errors.New("Lable 时间范围无效")
	}
	return nil
}

func (p *foundationCloudDragon) issueCloudDragonToken(ctx context.Context) (string, error) {
	body := cloudDragonRecord{"appId": p.account, "credential": p.credential}
	if p.heds {
		body = cloudDragonRecord{"data": cloudDragonRecord{"type": "JWT-Token", "attributes": cloudDragonRecord{
			"method": "CREATE", "account": p.account, "secret": p.credential, "project": p.cloudProject, "enterprise": p.enterprise,
		}}}
	}
	res, err := p.cloudDragonJSON(ctx, http.MethodPost, p.tokenURL, "", body)
	if err != nil {
		return "", errors.New("无法取得 CloudDragon SOA 令牌")
	}
	tokenField := "result"
	if p.heds {
		tokenField = "access_token"
	}
	code := cloudDragonText(res, "code")
	value := cloudDragonText(res, tokenField)
	if value == "" {
		wrapped := "data"
		if code == "201" {
			wrapped = "msg"
		}
		fields, _ := res[wrapped].(map[string]any)
		value = cloudDragonText(fields, tokenField)
	}
	if code != "" && code != "200" && code != "201" {
		return "", errors.New("CloudDragon SOA 提供方拒绝授权")
	}
	if value == "" || len(value) > 32<<10 || strings.ContainsAny(value, "\r\n\x00") {
		return "", errors.New("CloudDragon SOA 回执缺少可用令牌")
	}
	return value, nil
}

func (p *foundationCloudDragon) cloudDragonCatalog(ctx context.Context, repo, token string, in cloudDragonRecord) ([]cloudDragonRecord, error) {
	list := []cloudDragonRecord{}
	for page := 1; page <= 100; page++ {
		target := *p.catalog
		query := url.Values{}
		if p.heds {
			target = *target.JoinPath("clouddragon", "search")
			query.Set("tenantId", p.enterprise)
			query.Set("tenantProjectId", repo)
			query.Set("artifactoryRepoName", "ProductRelease")
		} else {
			query.Set("pageNo", strconv.Itoa(page))
			query.Set("pageSize", "100")
			query.Set("appSystemId", repo)
			query.Set("stageName", cloudDragonText(in, "stageName"))
			query.Set("platForm", cloudDragonPlatform(in))
		}
		target.RawQuery = query.Encode()
		data, err := p.cloudDragonJSON(ctx, http.MethodGet, &target, token, nil)
		if err != nil {
			return nil, errors.New("CloudDragon 制品目录查询失败")
		}
		raw, present := data["list"].([]any)
		if !present {
			raw, present = data["data"].([]any)
			if !present {
				if wrapped, ok := data["data"].(map[string]any); ok {
					raw, present = wrapped["list"].([]any)
				}
			}
		}
		if !present || len(raw) > 10000 {
			return nil, errors.New("CloudDragon 制品目录响应无效")
		}
		for _, entry := range raw {
			fields, ok := entry.(map[string]any)
			if !ok || !validCloudDragonID(cloudDragonText(fields, "artifactId")) {
				continue
			}
			if sourceRepo := cloudDragonText(fields, "repoName"); sourceRepo != "" && sourceRepo != repo {
				continue
			}
			projected := cloudDragonProjectArtifact(fields, repo)
			for _, key := range []string{"version", "buildName", "packageName"} {
				filter := cloudDragonText(in, key)
				if filter != "" && !strings.Contains(cloudDragonText(projected, key), filter) {
					projected = nil
					break
				}
			}
			if projected != nil {
				list = append(list, projected)
			}
		}
		total, _ := strconv.Atoi(cloudDragonText(data, "count"))
		if p.heds || len(raw) < 100 || total > 0 && page*100 >= total {
			if p.heds {
				sort.SliceStable(list, func(i, j int) bool {
					return cloudDragonText(list[i], "createdDate") > cloudDragonText(list[j], "createdDate")
				})
			}
			return list, nil
		}
	}
	return nil, errors.New("CloudDragon 仓库目录超过查询范围，请缩小筛选条件")
}

func cloudDragonPlatform(in cloudDragonRecord) string {
	if value := cloudDragonText(in, "platForm"); strings.EqualFold(value, "clouddragon") {
		return value
	}
	return "CloudDragon"
}

func cloudDragonProjectArtifact(raw cloudDragonRecord, repo string) cloudDragonRecord {
	out := cloudDragonRecord{"repoName": repo}
	for target, source := range map[string]string{
		"packageID": "artifactId", "packageName": "artifactName", "downLoadUrl": "artifactUrl", "signatureUrl": "signatureUrl",
		"projectId": "projectId", "version": "productRelease", "versionName": "versionName", "buildName": "buildName",
		"branchName": "branchName", "operatorId": "operatorId", "createdDate": "createdDate",
	} {
		out[target] = cloudDragonText(raw, source)
	}
	if cloudDragonText(out, "operatorId") == "" {
		out["operatorId"] = cloudDragonText(raw, "transferBy")
	}
	if cloudDragonText(out, "createdDate") == "" {
		out["createdDate"] = cloudDragonText(raw, "artifactGenerateDate")
	}
	return out
}

func (p *foundationCloudDragon) cloudDragonJSON(ctx context.Context, method string, target *url.URL, token string, body cloudDragonRecord) (cloudDragonRecord, error) {
	var wire []byte
	if body != nil {
		var err error
		wire, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	res, err := p.cloudDragonRequest(ctx, method, target, token, bytes.NewReader(wire))
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
	if err != nil || len(raw) > 8<<20 {
		return nil, errors.New("CloudDragon 响应无效")
	}
	reader := json.NewDecoder(bytes.NewReader(raw))
	reader.UseNumber()
	var result cloudDragonRecord
	if err := reader.Decode(&result); err != nil || result == nil || reader.Decode(new(any)) != io.EOF {
		return nil, errors.New("CloudDragon 响应不是有效对象")
	}
	if code := cloudDragonText(result, "code"); code != "" && code != "200" && !(method == http.MethodPost && code == "201") {
		return nil, errors.New("CloudDragon 未确认操作")
	}
	return result, nil
}

func (p *foundationCloudDragon) cloudDragonRequest(ctx context.Context, method string, target *url.URL, token string, body io.Reader) (*http.Response, error) {
	if err := objectstore.CheckOutboundURLPolicy(ctx, target.String()); err != nil {
		return nil, errors.New("CloudDragon 目标地址未通过安全策略校验: " + err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, errors.New("CloudDragon 请求无效")
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	res, err := p.client.Do(req)
	if err != nil {
		return nil, errors.New("CloudDragon 提供方不可用")
	}
	if res.StatusCode != http.StatusOK && !(method == http.MethodPost && res.StatusCode == http.StatusCreated) {
		res.Body.Close()
		return nil, errors.New("CloudDragon 未确认请求")
	}
	return res, nil
}

func (s *Server) importCloudDragonArtifact(ctx context.Context, p *foundationCloudDragon, app, actor, repo string, in cloudDragonRecord) (cloudDragonRecord, error) {
	id, name := cloudDragonText(in, "packageID"), cloudDragonText(in, "packageName")
	if !validCloudDragonID(id) || !validCloudDragonID(name) || p.signatureBase == nil ||
		!filepath.IsAbs(p.trustFile) || !filepath.IsAbs(p.openssl) {
		return nil, errors.New("缺少已登记的 CloudDragon 制品、签名端点或信任证书")
	}
	token, err := p.issueCloudDragonToken(ctx)
	if err != nil {
		return nil, err
	}
	list, err := p.cloudDragonCatalog(ctx, repo, token, cloudDragonRecord{"packageName": name, "stageName": cloudDragonText(in, "stageName"), "platForm": cloudDragonPlatform(in)})
	if err != nil {
		return nil, err
	}
	var artifact cloudDragonRecord
	for _, entry := range list {
		if cloudDragonText(entry, "packageID") == id && cloudDragonText(entry, "packageName") == name {
			if artifact != nil {
				return nil, errors.New("CloudDragon 制品标识不唯一")
			}
			artifact = entry
		}
	}
	if artifact == nil {
		return nil, errors.New("没有找到当前环境已登记仓库中的此制品")
	}
	for _, field := range []string{"downLoadUrl", "signatureUrl", "version"} {
		if provided := cloudDragonText(in, field); provided != "" && provided != cloudDragonText(artifact, field) {
			return nil, errors.New("CloudDragon 制品选择与目录回执不一致")
		}
	}
	signature, err := trustedCloudDragonSignature(p.signatureBase, cloudDragonText(artifact, "signatureUrl"))
	if err != nil {
		return nil, err
	}
	target := p.catalog.JoinPath(id)
	target.RawQuery = url.Values{"platForm": {cloudDragonPlatform(in)}, "userId": {actor}}.Encode()
	staging, release, err := software.NewDownloadStage()
	if err != nil {
		return nil, errors.New("无法准备 CloudDragon 制品暂存")
	}
	defer release()
	contentPath, sigPath := filepath.Join(staging, "artifact"), filepath.Join(staging, "signature")
	size, checksum, err := p.stageCloudDragonFile(ctx, target, token, contentPath, cloudDragonMaxArtifact)
	if err != nil {
		return nil, err
	}
	if _, _, err := p.stageCloudDragonFile(ctx, signature, p.signatureToken, sigPath, 4<<20); err != nil {
		return nil, errors.New("无法取得可信 CloudDragon CMS 签名")
	}
	if err := p.verifyCloudDragonCMS(ctx, contentPath, sigPath); err != nil {
		return nil, err
	}
	version := cloudDragonText(artifact, "version")
	if !validCloudDragonID(version) {
		version = "v0"
	}
	location := path.Join(app, "CloudDragon", version, checksum, name)
	var occupied bool
	if err := s.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM ops_file_t WHERE id=$1"+
		" AND (appid IS DISTINCT FROM $2 OR source IS DISTINCT FROM 'CloudDragon'))", id, app).Scan(&occupied); err != nil {
		return nil, errors.New("无法核对 CloudDragon 制品登记")
	}
	if occupied {
		return nil, errors.New("制品标识已经属于其他应用或来源")
	}
	if err := s.publishCloudDragonOBS(ctx, p.obsMode, location, contentPath, checksum, size); err != nil {
		return nil, err
	}
	kind := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.New("无法登记 CloudDragon 文件")
	}
	defer tx.Rollback()
	staged, err := os.Open(contentPath)
	if err != nil {
		return nil, errors.New("CloudDragon 制品暂存文件不可用")
	}
	defer staged.Close()
	if err := software.SaveStream(ctx, tx, app, actor, location, staged, size); err != nil {
		return nil, errors.New("无法保存 CloudDragon 制品文件")
	}
	var md5Hex string
	if err := tx.QueryRowContext(ctx, "SELECT md5(contents) FROM "+store.LegacyTablePrefix+"transfer_file WHERE appid=$1 AND pathname=$2",
		app, "/"+location).Scan(&md5Hex); err != nil {
		return nil, errors.New("无法核对已保存的 CloudDragon 文件")
	}
	result, err := tx.ExecContext(ctx, `
INSERT INTO ops_file_t(id,appid,file_name,file_url,version,source,type,file_size,file_md5,created_date,last_updated_date)
 VALUES($1,$2,$3,$4,$5,'CloudDragon',$6,$7,$8,now(),now())
 ON CONFLICT(id) DO UPDATE SET file_name=excluded.file_name,file_url=excluded.file_url,version=excluded.version,
 type=excluded.type,file_size=excluded.file_size,file_md5=excluded.file_md5,last_updated_date=now()
 WHERE ops_file_t.appid=excluded.appid AND ops_file_t.source='CloudDragon'`, id, app, name, location, version, kind, strconv.FormatInt(size, 10), md5Hex)
	if err != nil {
		return nil, errors.New("无法登记 CloudDragon 制品目录")
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return nil, errors.New("制品标识已经属于其他应用或来源")
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.New("无法提交 CloudDragon 制品")
	}
	return cloudDragonRecord{"id": id, "appid": app, "fileName": name, "fileUrl": location, "fileSize": strconv.FormatInt(size, 10),
		"source": "CloudDragon", "type": kind, "version": version, "sha256": checksum, "fileMd5": md5Hex}, nil
}

func trustedCloudDragonSignature(base *url.URL, raw string) (*url.URL, error) {
	signature, err := url.Parse(raw)
	if err != nil || raw == "" || signature.User != nil || signature.Fragment != "" || signature.Opaque != "" {
		return nil, errors.New("CloudDragon 制品缺少有效签名路径")
	}
	target := base.ResolveReference(signature)
	prefix := strings.TrimSuffix(path.Clean(base.Path), "/") + "/"
	if target.Scheme != "https" || !strings.EqualFold(target.Host, base.Host) || path.Clean(target.Path) != target.Path ||
		!strings.HasPrefix(target.Path, prefix) || target.Path == prefix {
		return nil, errors.New("CloudDragon 签名链接不属于已登记端点")
	}
	return target, nil
}

func (p *foundationCloudDragon) stageCloudDragonFile(ctx context.Context, target *url.URL, token, filename string, limit int64) (int64, string, error) {
	resp, err := p.cloudDragonRequest(ctx, http.MethodGet, target, token, nil)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	if resp.ContentLength > limit {
		return 0, "", errors.New("CloudDragon 文件超过大小限制")
	}
	file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 0, "", errors.New("无法暂存 CloudDragon 文件")
	}
	sum := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(file, sum), io.LimitReader(resp.Body, limit+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || n == 0 || n > limit || resp.ContentLength > 0 && n != resp.ContentLength {
		return 0, "", errors.New("CloudDragon 文件读取不完整")
	}
	return n, hex.EncodeToString(sum.Sum(nil)), nil
}

func (p *foundationCloudDragon) verifyCloudDragonCMS(ctx context.Context, file, signature string) error {
	for _, format := range []string{"DER", "PEM"} {
		cmd := exec.CommandContext(ctx, p.openssl, "cms", "-verify", "-binary", "-inform", format, "-in", signature,
			"-content", file, "-CAfile", p.trustFile, "-out", os.DevNull)
		if err := cmd.Run(); err == nil {
			return nil
		}
	}
	return errors.New("CloudDragon 文件 CMS 签名校验失败")
}
