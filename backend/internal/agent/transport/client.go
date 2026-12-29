package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"hiops/internal/agentproto"
)

type Options struct {
	BuildVersion   string
	BuildRevision  string
	EnrollmentDir  string
	ServerURL      string
	NodeID         string
	Token          string
	Root           string
	ServicesFile   string
	ExchangeRoot   string
	ExchangePrefix string
	PeerChecksFile string
	PollInterval   time.Duration
	// HeartbeatInterval is how long the node may go without polling before it sends a
	// heartbeat (default 30 seconds).
	HeartbeatInterval time.Duration
	InventoryInterval time.Duration
	ReportInventory   *bool
	AllowInsecureHTTP bool
}

type Work struct {
	PackageFormat string `json:"packageFormat,omitempty"`
	ReleaseID     string `json:"releaseId"`
	TaskID        string `json:"taskId"`
	Attempt       int    `json:"attempt"`
	LeaseToken    string `json:"leaseToken"`
	LeaseSeconds  int    `json:"leaseSeconds"`
	Application   string `json:"application"`
	ArtifactID    string `json:"artifactId"`
	Filename      string `json:"filename"`
	SHA256        string `json:"sha256"`
	Size          int64  `json:"size"`
	Config        string `json:"config"`
	ConfigSHA256  string `json:"configSha256"`
	InstallKey    string `json:"installKey"`
	Cancel        bool   `json:"cancelRequested"`
	Reconcile     bool   `json:"reconcileOnly"`
}

type ReportReply struct {
	Accepted     bool `json:"accepted"`
	Cancel       bool `json:"cancelRequested"`
	LeaseSeconds int  `json:"leaseSeconds"`
}

type ResponseError struct {
	Code int
}

func (err *ResponseError) Error() string { return fmt.Sprintf("节点 API 返回 HTTP %d", err.Code) }

func (err *ResponseError) Temporary() bool {
	return err.Code >= 500 || err.Code == http.StatusTooManyRequests || err.Code == http.StatusRequestTimeout
}

type Client struct {
	Base     string
	Opts     Options
	HTTP     *http.Client
	lastPoll atomic.Pointer[time.Time]
}

func NewClient(opts Options) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(opts.ServerURL))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("服务器地址无效")
	}
	if u.Scheme == "http" && !opts.AllowInsecureHTTP {
		host := u.Hostname()
		if address := net.ParseIP(host); host != "localhost" && (address == nil || !address.IsLoopback()) {
			return nil, errors.New("非回环服务器地址需要 HTTPS")
		}
	}
	if opts.NodeID == "" || !SafeComponent(opts.NodeID, 128) || opts.Token == "" || len(opts.Token) > 1024 || len(strings.Fields(opts.Token)) != 1 || strings.TrimSpace(opts.Token) != opts.Token || opts.Root == "" {
		return nil, errors.New("节点标识、令牌和本地安装目录均必填")
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 3 * time.Second
	}
	root, err := EnsureRoot(opts.Root)
	if err != nil {
		return nil, err
	}
	opts.Root = root
	return &Client{
		Base: strings.TrimRight(u.String(), "/"),
		Opts: opts,
		HTTP: &http.Client{
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (c *Client) Request(ctx context.Context, method, path, lease string, body io.Reader) (*http.Response, error) {
	return c.RequestHeaders(ctx, method, path, lease, body, nil)
}

func (c *Client) RequestHeaders(ctx context.Context, method, path, lease string, body io.Reader, headers http.Header) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+c.Opts.Token)
	r.Header.Set("X-Node-ID", c.Opts.NodeID)
	if lease != "" {
		r.Header.Set("X-Lease-Token", lease)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	for key, values := range headers {
		for _, v := range values {
			r.Header.Set(key, v)
		}
	}
	// net/http does not infer a length for SectionReader. Only the
	// negotiated collection PUT uses this exact, rewindable range.
	if method == "PUT" && agentproto.SupportsCollection(r.Header.Values(agentproto.CollectionHeader)) {
		if part, ok := body.(*io.SectionReader); ok {
			r.ContentLength = part.Size()
		}
	}
	if path == agentproto.ReleaseClaimPath || path == agentproto.HeartbeatPath {
		r.Header.Set("X-HiOPS-Software-Install", "1")
		if v := c.Opts.BuildVersion; len(v) <= 96 && agentproto.ValidAgentVersion(v) {
			r.Header.Set(agentproto.AgentVersionHeader, v)
		}
		if rev := c.Opts.BuildRevision; agentproto.ValidAgentRevision(rev) {
			r.Header.Set(agentproto.AgentRevisionHeader, rev)
		}
	}
	res, err := c.HTTP.Do(r)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		res.Body.Close()
		return nil, &ResponseError{Code: res.StatusCode}
	}
	return res, nil
}

func (c *Client) Heartbeat(ctx context.Context) error {
	call, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := c.Request(call, http.MethodPost, agentproto.HeartbeatPath, "", nil)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// KeepHeartbeat 从最近一次轮询算起，忙时每个间隔只发一次心跳。
// 记录轮询开始时刻，以免长时间等待领取响应时也中断心跳。
func (c *Client) KeepHeartbeat(ctx context.Context) {
	interval := c.Opts.HeartbeatInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if last := c.lastPoll.Load(); last != nil {
			if remaining := interval - time.Since(*last); remaining > 0 {
				timer.Reset(remaining)
				continue
			}
		}
		timer.Reset(interval)
		if err := c.Heartbeat(ctx); err != nil && ctx.Err() == nil {
			if !failing {
				log.Printf("hiops-agent: 心跳失败: %v", err)
			}
			failing = true
		} else {
			failing = false
		}
	}
}

func (c *Client) Claim(ctx context.Context, headers http.Header) (agentproto.ClaimReply[Work], error) {
	now := time.Now()
	c.lastPoll.Store(&now)
	var result agentproto.ClaimReply[Work]
	call, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	res, err := c.RequestHeaders(call, http.MethodPost, agentproto.ReleaseClaimPath, "", nil, headers)
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	err = json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&result)
	return result, err
}

func (c *Client) Report(ctx context.Context, w *Work, status string, progress int, message string) (ReportReply, error) {
	request := struct {
		LeaseToken string `json:"leaseToken"`
		Status     string `json:"status"`
		Progress   int    `json:"progress"`
		Message    string `json:"message"`
	}{w.LeaseToken, status, progress, message}
	raw, err := json.Marshal(request)
	var answer ReportReply
	if err != nil {
		return answer, err
	}
	call, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	res, err := c.Request(call, http.MethodPost, agentproto.TaskPath(w.TaskID)+agentproto.TaskReport, "", bytes.NewReader(raw))
	if err != nil {
		return answer, err
	}
	defer res.Body.Close()
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&answer); err != nil {
		return answer, err
	}
	if !answer.Accepted {
		return answer, errors.New("回报未确认")
	}
	return answer, nil
}

func (c *Client) Terminal(ctx context.Context, w *Work, status string, progress int, message string) {
	limit, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	for limit.Err() == nil {
		_, err := c.Report(limit, w, status, progress, message)
		if err == nil {
			return
		}
		var response *ResponseError
		if errors.As(err, &response) && !response.Temporary() {
			return
		}
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-limit.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
