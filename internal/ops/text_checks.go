package ops

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf16"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

const EncryptPath = httpx.LegacyPrefix + "/model/api/common/encrypt"
const TextCheckPath = httpx.LegacyPrefix + "/system/api/" + httpx.LegacyTextCheckSegment + "/checkSensitive"

var companyTerm = regexp.MustCompile(`(?i)forbidden_term|敏感测试词`)
var codeName = regexp.MustCompile(`(?i)HIS`)
var codeTerm = regexp.MustCompile(`(?i)(^HIS$|^HIS[^A-Z]|[^A-Z]HIS[^A-Z]|[^A-Z]HIS$)`)

func (s opsService) registerTextChecks(mux *http.ServeMux) {
	mux.HandleFunc("POST "+EncryptPath, s.protectText)
	mux.HandleFunc("POST "+TextCheckPath, s.checkSensitive)
}
func (s opsService) protectText(w http.ResponseWriter, r *http.Request) {
	v, ok := s.authorize(w, r, false)
	if !ok {
		return
	}
	if v.Role == "viewer" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	var in struct {
		Message string `json:"message"`
	}
	out := wire.Response{Code: "5000", Message: "message不能为空", Data: []any{}}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&in); err == nil && strings.TrimSpace(in.Message) != "" {
		value := in.Message
		if !strings.HasPrefix(value, objectstore.SM4ValuePrefix) && !strings.HasPrefix(value, objectstore.AESValuePrefix) {
			var err error
			if s.useSM4 {
				value, err = objectstore.EncryptSM4Value(in.Message, s.sm4Key)
			} else {
				var key []byte
				key, err = hex.DecodeString(s.configKey)
				if err == nil {
					value, err = objectstore.EncryptValue(in.Message, key)
				}
			}
			if err != nil {
				out.Message = "本地配置密钥不可用"
				wire.Write(w, r, out)
				return
			}
		}
		out = wire.Response{Code: "200", Message: "SUCCESS", Data: value}
	}
	w.Header().Set("Cache-Control", "no-store")
	wire.Write(w, r, out)
}
func (s opsService) checkSensitive(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorize(w, r, false); !ok {
		return
	}
	var in struct {
		Content []string `json:"content"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&in); err != nil || len(in.Content) == 0 {
		httpx.SystemResult(w, httpx.JSONMap{"status": "1001", "code": "201", "message": "invalid content"}, nil)
		return
	}
	result := make([]httpx.JSONMap, 0, len(in.Content))
	for _, value := range in.Content {
		// Java and browser string offsets both count UTF-16 code units.
		offsets := make(map[int]int, len(value)+1)
		units := 0
		for i, r := range value {
			offsets[i] = units
			units += utf16.RuneLen(r)
		}
		offsets[len(value)] = units
		hits := []httpx.JSONMap{}
		for _, span := range companyTerm.FindAllStringIndex(value, -1) {
			hits = append(hits, httpx.JSONMap{"key": value[span[0]:span[1]], "start": offsets[span[0]], "end": offsets[span[1]] - 1})
		}
		for _, span := range codeTerm.FindAllStringIndex(value, -1) {
			word := value[span[0]:span[1]]
			pos := codeName.FindStringIndex(word)
			if pos != nil {
				begin := offsets[span[0]+pos[0]]
				hits = append(hits, httpx.JSONMap{"key": word[pos[0]:pos[1]], "start": begin, "end": begin + 2})
			}
		}
		state := "ok"
		if len(hits) > 0 {
			state = "fail"
		}
		result = append(result, httpx.JSONMap{state: hits})
	}
	httpx.SystemResult(w, httpx.SystemOK("success", result), nil)
}
