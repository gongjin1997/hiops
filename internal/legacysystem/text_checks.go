package legacysystem

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf16"

	"liveops/internal/legacymodel"
	"liveops/internal/legacyobject"
)

const EncryptPath = "/liveops/model/api/common/encrypt"
const TextCheckPath = "/liveops/system/api/romaCommon/checkSensitive"

var companyTerm = regexp.MustCompile(`(?i)华.{0,3}为|huawei|鸿源云道`)
var codeName = regexp.MustCompile(`(?i)HIS`)
var codeTerm = regexp.MustCompile(`(?i)(^HIS$|^HIS[^A-Z]|[^A-Z]HIS[^A-Z]|[^A-Z]HIS$)`)

func (s Service) registerTextChecks(mux *http.ServeMux) {
	mux.HandleFunc("POST "+EncryptPath, s.protectText)
	mux.HandleFunc("POST "+TextCheckPath, s.checkSensitive)
}
func (s Service) protectText(w http.ResponseWriter, r *http.Request) {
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
	out := legacymodel.Response{Code: "5000", Message: "message不能为空", Data: []any{}}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&in); err == nil && strings.TrimSpace(in.Message) != "" {
		value := in.Message
		if !strings.HasPrefix(value, legacyobject.SM4ValuePrefix) && !strings.HasPrefix(value, legacyobject.AESValuePrefix) {
			var err error
			if s.useSM4 {
				value, err = legacyobject.EncryptSM4Value(in.Message, s.sm4Key)
			} else {
				var key []byte
				key, err = hex.DecodeString(s.configKey)
				if err == nil {
					value, err = legacyobject.EncryptValue(in.Message, key)
				}
			}
			if err != nil {
				out.Message = "本地配置密钥不可用"
				legacymodel.Write(w, r, out)
				return
			}
		}
		out = legacymodel.Response{Code: "200", Message: "SUCCESS", Data: value}
	}
	w.Header().Set("Cache-Control", "no-store")
	legacymodel.Write(w, r, out)
}
func (s Service) checkSensitive(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorize(w, r, false); !ok {
		return
	}
	var in struct {
		Content []string `json:"content"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&in); err != nil || len(in.Content) == 0 {
		systemResult(w, jsonMap{"status": "1001", "code": "201", "message": "invalid content"}, nil)
		return
	}
	result := make([]jsonMap, 0, len(in.Content))
	for _, value := range in.Content {
		// Java and browser string offsets both count UTF-16 code units.
		offsets := make(map[int]int, len(value)+1)
		units := 0
		for i, r := range value {
			offsets[i] = units
			units += utf16.RuneLen(r)
		}
		offsets[len(value)] = units
		hits := []jsonMap{}
		for _, span := range companyTerm.FindAllStringIndex(value, -1) {
			hits = append(hits, jsonMap{"key": value[span[0]:span[1]], "start": offsets[span[0]], "end": offsets[span[1]] - 1})
		}
		for _, span := range codeTerm.FindAllStringIndex(value, -1) {
			word := value[span[0]:span[1]]
			pos := codeName.FindStringIndex(word)
			if pos != nil {
				begin := offsets[span[0]+pos[0]]
				hits = append(hits, jsonMap{"key": word[pos[0]:pos[1]], "start": begin, "end": begin + 2})
			}
		}
		state := "ok"
		if len(hits) > 0 {
			state = "fail"
		}
		result = append(result, jsonMap{state: hits})
	}
	systemResult(w, systemOK("success", result), nil)
}
