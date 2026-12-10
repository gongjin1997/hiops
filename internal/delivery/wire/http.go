package wire

import (
	"bytes"
	"encoding/json"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

type Response struct {
	Code    string `json:"code"`
	Data    any    `json:"data,omitempty"`
	Message string `json:"message"`
}

func Write(w http.ResponseWriter, r *http.Request, result Response) {
	WriteStatus(w, r, http.StatusOK, result)
}

func WriteStatus(w http.ResponseWriter, r *http.Request, status int, result Response) {
	w.Header().Set("Content-Type", responseMediaType(r.Header.Values("Accept")))
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(result); err != nil {
		return
	}
	payload := bytes.TrimSuffix(body.Bytes(), []byte{'\n'})
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	if status > 0 && status != http.StatusOK {
		w.WriteHeader(status)
	}
	if r.Method != http.MethodHead {
		_, _ = w.Write(payload)
	}
}

func responseMediaType(accept []string) string {
	best, bestQuality, bestPriority := "application/json", -1.0, -1
	for _, header := range accept {
		for _, raw := range strings.Split(header, ",") {
			mediaType, params, err := mime.ParseMediaType(raw)
			if err != nil || !strings.Contains(mediaType, "/") {
				continue
			}
			quality := 1.0
			if q, ok := params["q"]; ok {
				quality, err = strconv.ParseFloat(q, 64)
				if err != nil || quality < 0 || quality > 1 {
					continue
				}
				delete(params, "q")
			}
			priority := 2
			if strings.Contains(mediaType, "*") {
				priority = 1
				if mediaType == "*/*" {
					priority = 0
				}
				mediaType = "application/json"
			}
			if quality > bestQuality || quality == bestQuality && priority > bestPriority {
				best, bestQuality, bestPriority = strings.ReplaceAll(mime.FormatMediaType(mediaType, params), "; ", ";"), quality, priority
			}
		}
	}
	return best
}
