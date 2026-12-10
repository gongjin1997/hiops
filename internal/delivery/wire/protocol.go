package wire

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/objectstore"
)

const Prefix = httpx.LegacyPrefix + "/model/api/deploy/project"

const (
	RuleFoundationPrefix  = httpx.LegacyPrefix + "/foundation/api/project/"
	RuleModelPrefix       = httpx.LegacyPrefix + "/model/api/project/"
	MaskedStorageKey      = "********"
	ProtectedGlobalPrefix = httpx.LegacySecretPrefix
)

var RuleVariable = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type Object = map[string]any
type Result = Response

func Success(v any) Result {
	if v == nil {
		v = []any{}
	}
	return Result{Code: "200", Data: v, Message: "SUCCESS"}
}

func Bad(s string) Result                { return Result{Code: "5000", Data: []any{}, Message: s} }
func SystemError() Result                { return Result{Code: "201", Message: "系统错误！"} }
func DBError() Result                    { return Result{Code: "201", Message: "数据操作失败！"} }
func MissingID() Result                  { return Bad("id不能为空") }
func Domain(message string) Result       { return Bad(message) }
func PreparationMessage(s string) Result { return Result{Code: "200", Data: []any{}, Message: s} }

type Service struct {
	DB            *sql.DB
	CredentialKey string
	ProjectID     string
}

type Handler func(*sql.Tx, *http.Request, Object) (Result, error)

type Route struct {
	Method, Suffix string
	Body           bool
	Invoke         Handler
}

func Mount(mux *http.ServeMux, wrap func(http.Handler) http.Handler, prefix string, routes []Route, s Service, storage objectstore.ObjectStore) {
	for _, v := range routes {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var data Object
			if v.Body {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					Write(w, r, Result{Code: "201", Message: "api请求数据解析失败"})
					return
				}
				value, problem := ParseJSON(string(raw), '{')
				if problem != "" {
					Write(w, r, Bad(problem+"  请检查参数中的JSON类型参数"))
					return
				}
				data = AsObject(value)
				if data == nil {
					Write(w, r, Result{Code: "201", Message: "api请求数据解析失败"})
					return
				}
			}
			if prefix == Prefix && v.Suffix == "/import/"+httpx.LegacyStoreType {
				key := Str(data["filePath"])
				if strings.HasSuffix(key, "/") {
					Write(w, r, Bad("文件路径不能以/结尾"))
					return
				}
				raw, err := storage.Get(r.Context(), Str(data["bucketName"]), key)
				if err != nil {
					Write(w, r, SystemError())
					return
				}
				if strings.TrimSpace(string(raw)) == "" {
					Write(w, r, Bad("对象存储文件内容不能为空"))
					return
				}
				value, problem := ParseJSON(string(raw), '{')
				if problem != "" {
					Write(w, r, Bad(problem+"  请检查参数中的JSON类型参数"))
					return
				}
				data = AsObject(value)
				if data == nil {
					Write(w, r, SystemError())
					return
				}
			}
			tx, err := s.DB.BeginTx(r.Context(), nil)
			if err != nil {
				Write(w, r, DBError())
				return
			}
			defer tx.Rollback()
			out, err := v.Invoke(tx, r, data)
			if err != nil {
				out = DBError()
			} else if out.Code == "200" {
				if err = tx.Commit(); err != nil {
					out = DBError()
				}
			}
			Write(w, r, out)
		})
		if wrap != nil {
			h = wrap(h)
		}
		pattern := v.Method + " " + prefix + v.Suffix
		mux.Handle(pattern, h)
		mux.Handle(pattern+"/{$}", h)
	}
}

func MountExact(mux *http.ServeMux, wrap func(http.Handler) http.Handler, method, path string, handle http.HandlerFunc) {
	var h http.Handler = handle
	if wrap != nil {
		h = wrap(h)
	}
	mux.Handle(method+" "+path, h)
	mux.Handle(method+" "+path+"/{$}", h)
}

func Str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

func Actor(r *http.Request) string {
	if id := r.Header.Get("userid"); id != "" {
		return id
	}
	return ""
}

func Document(v any) string { return Str(v) }
func EmptyObj() Object      { return Object{} }
func AsObject(v any) Object { o, _ := v.(map[string]any); return o }

func DecodeDoc(v string) (Object, error) {
	raw, problem := ParseJSON(v, '{')
	o := AsObject(raw)
	if problem != "" || o == nil {
		return nil, errors.New("invalid stored object")
	}
	return o, nil
}

func ProjectID(r *http.Request) string { return r.URL.Query().Get("id") }

func Date(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

type Column struct {
	Key, SQL, Title string
	Width           float64
}

type PreparationField struct {
	Column, Key string
}

func OpaquePreparationValue(v string) bool {
	return strings.HasPrefix(v, "SM4GCM:") || strings.HasPrefix(v, "AESGCM:")
}

type RuleArgumentError string

func (e RuleArgumentError) Error() string { return string(e) }

func ValidTemplatePath(value string) bool {
	return value != "." && fs.ValidPath(value) && filepath.IsLocal(filepath.FromSlash(value)) &&
		!strings.ContainsAny(value, "\\\x00")
}

func TemplateBucketAllowed(opts Options, bucket string) bool {
	return bucket != "" && (bucket == opts.Storage.DefaultBucket || bucket == opts.VersionSourceBucket)
}

func ParameterValueSensitive(value, tag string) bool {
	return tag == "1" || tag == "true" || strings.HasPrefix(value, ProtectedGlobalPrefix)
}

func VisibleParameterValue(value, tag, scope, credential string, reveal bool) (string, string) {
	if !ParameterValueSensitive(value, tag) {
		return value, ""
	}
	if !reveal {
		return MaskedStorageKey, ""
	}
	if !strings.HasPrefix(value, ProtectedGlobalPrefix) {
		return "", "历史加密参数需先迁入本地密钥"
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, ProtectedGlobalPrefix))
	if err != nil {
		return "", "参数密文格式无效"
	}
	plain, err := keyring.OpenCredential(credential, scope, raw)
	if err != nil {
		return "", "无法读取加密参数"
	}
	return plain, ""
}
