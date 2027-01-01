package artifact

import (
	"database/sql"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"hiops/internal/httpx"
)

type StartUpload struct {
	Size   string `json:"sizeBytes" label:"文件字节总数（十进制）" required:"true"`
	SHA256 string `json:"sha256" label:"文件 SHA-256" required:"true"`
}
type UploadProgress struct {
	ID         string `json:"id" label:"上传编号" required:"true"`
	Received   string `json:"receivedBytes" label:"已确认字节数（十进制）" required:"true"`
	ChunkBytes int    `json:"chunkBytes" label:"每个完整分块的字节数" required:"true"`
	Ready      bool   `json:"ready" label:"整文件已校验" required:"true"`
}

type UploadReference struct {
	UploadID string `json:"uploadId" label:"已校验的上传编号" required:"true"`
}

type Authorize func(http.ResponseWriter, *http.Request) (Owner, bool)

// RegisterUploads gives each business entry point the same transfer protocol
// while retaining its own role, environment and session checks.
func (s Store) RegisterUploads(mux *http.ServeMux, routes *httpx.RouteRegistry, base, permission string, authorize Authorize) {
	register := func(method, suffix, summary, media string, body, reply any, fn func(http.ResponseWriter, *http.Request, Owner)) {
		httpx.RegisterAPI(mux, routes, httpx.RouteSpec{Method: method, Pattern: base + "/uploads" + suffix, Permission: permission, Scope: httpx.ScopeEnvironment, Summary: summary,
			Request: body, RequestMediaType: media, NoRequestBody: body == nil, Response: reply}, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			if o, ok := authorize(w, r); ok {
				fn(w, r, o)
			}
		})
	}
	register("POST", "", "按文件长度和摘要开始或恢复上传", "", StartUpload{}, UploadProgress{}, s.start)
	register("PUT", "/{upload}/parts/{offset}/{sha256}", "按字节偏移写入并校验一个制品块", "application/octet-stream", []byte{}, UploadProgress{}, s.receive)
	register("DELETE", "/{upload}", "放弃当前账号尚未提交的上传", "", nil, nil, s.abandon)
}

func (s Store) start(w http.ResponseWriter, r *http.Request, o Owner) {
	var in StartUpload
	if !httpx.DecodeLimit(w, r, &in, 1024) {
		return
	}
	size, err := strconv.ParseInt(in.Size, 10, 64)
	if err != nil || size < 0 || strconv.FormatInt(size, 10) != in.Size {
		httpx.FailField(w, "sizeBytes", "请提供非负的十进制字节数")
		return
	}
	if !digestPattern.MatchString(in.SHA256) {
		httpx.FailField(w, "sha256", "请提供文件的 SHA-256 小写摘要")
		return
	}
	u, err := s.Begin(r.Context(), o, size, in.SHA256)
	progress(w, u, err)
}

func (s Store) receive(w http.ResponseWriter, r *http.Request, o Owner) {
	offset, err := strconv.ParseInt(r.PathValue("offset"), 10, 64)
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || offset < 0 || offset%BlockBytes != 0 || media != "application/octet-stream" || !digestPattern.MatchString(r.PathValue("sha256")) {
		httpx.Fail(w, 400, "请提供二进制分块、正确的偏移和分块摘要")
		return
	}
	if r.ContentLength > BlockBytes {
		httpx.Fail(w, 422, "分块超过协商的块大小")
		return
	}
	httpx.AllowLongTransfer(w)
	// ReadFull on the declared bytes plus an EOF check avoids io.ReadAll's
	// repeated reallocations and also handles chunked HTTP requests.
	data := make([]byte, BlockBytes+1)
	n, err := readBlock(r.Body, data)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	data = data[:n]
	if err != nil || len(data) > BlockBytes || r.ContentLength >= 0 && r.ContentLength != int64(len(data)) {
		httpx.Fail(w, 400, "分块长度不一致，请重传")
		return
	}
	u, err := s.Put(r.Context(), o, r.PathValue("upload"), offset, data, r.PathValue("sha256"))
	progress(w, u, err)
}

func (s Store) abandon(w http.ResponseWriter, r *http.Request, o Owner) {
	if err := s.Discard(r.Context(), o, r.PathValue("upload")); err != nil {
		RespondError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func progress(w http.ResponseWriter, u Upload, err error) {
	if err != nil {
		RespondError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, UploadProgress{ID: u.ID, ChunkBytes: BlockBytes, Received: strconv.FormatInt(u.Size, 10), Ready: u.Ready()})
}

func RespondError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrStorage):
		httpx.Fail(w, 503, ErrStorage.Error())
	case errors.Is(err, ErrInvalid):
		httpx.Fail(w, 422, ErrInvalid.Error())
	case errors.Is(err, ErrIntegrity):
		httpx.Fail(w, 422, ErrIntegrity.Error())
	case errors.Is(err, ErrConflict):
		httpx.Fail(w, 409, ErrConflict.Error())
	case errors.Is(err, ErrIncomplete), errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, 409, ErrIncomplete.Error())
	case errors.Is(err, io.ErrUnexpectedEOF):
		httpx.Fail(w, 400, "文件传输中断")
	default:
		httpx.InternalError(w, err)
	}
}

// StreamBody keeps single-request command-line imports alive while bytes flow.
func StreamBody(w http.ResponseWriter, r *http.Request) {
	r.Body = &idleBody{r.Body, http.NewResponseController(w)}
}

type idleBody struct {
	io.ReadCloser
	rc *http.ResponseController
}

func (r *idleBody) Read(b []byte) (int, error) {
	deadline := time.Now().Add(httpx.LongTransferTimeout)
	_ = r.rc.SetReadDeadline(deadline)
	_ = r.rc.SetWriteDeadline(deadline)
	return r.ReadCloser.Read(b)
}
