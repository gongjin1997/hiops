package observe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hiops/internal/outbound"
)

const (
	maxHTTPCheckBodyBytes = 256 << 10
	maxHTTPCheckRedirects = 3
)

// PlatformRunner executes platform-side HTTP and TCP service checks with outbound SSRF protection.
type PlatformRunner struct {
	// PolicyCheck validates outbound URLs (and synthetic http://host:port for TCP) against SSRF rules.
	// Defaults to outbound.CheckOutboundURLPolicy when nil.
	PolicyCheck func(ctx context.Context, rawURL string) error
	// Sleep waits for startup delay or retry interval; defaults to context-aware timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// Now returns current time; defaults to time.Now.
	Now func() time.Time
}

var serviceCheckPurpose = outbound.Purpose{
	Name:         "service-check",
	UserSupplied: true,
}

// DefaultPlatformRunner returns a PlatformRunner configured with production strict user-supplied SSRF protection.
func DefaultPlatformRunner() *PlatformRunner {
	return &PlatformRunner{
		Sleep: contextSleep,
		Now:   time.Now,
	}
}

func contextSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (r *PlatformRunner) policyCheck(ctx context.Context, rawURL string) error {
	if r != nil && r.PolicyCheck != nil {
		return r.PolicyCheck(ctx, rawURL)
	}
	return outbound.CheckPurposeURL(ctx, nil, serviceCheckPurpose, rawURL)
}

func (r *PlatformRunner) sleep(ctx context.Context, d time.Duration) error {
	if r != nil && r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	return contextSleep(ctx, d)
}

func (r *PlatformRunner) now() time.Time {
	if r != nil && r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Execute runs all configured attempts for a platform-side check definition and evaluates the final verdict.
func (r *PlatformRunner) Execute(ctx context.Context, def CheckDefinition) (CheckEvaluation, []CheckResult) {
	if err := NormalizeAndValidateCheck(&def, true); err != nil {
		res := CheckResult{
			CheckID:   def.ID,
			CheckName: def.Name,
			CheckType: def.CheckType,
			Executor:  def.Executor,
			Attempt:   1,
			Verdict:   VerdictFailed,
			Message:   err.Error(),
			CheckedAt: r.now(),
		}
		return EvaluateAttempts([]CheckResult{res}, def.PassThresholdPercent), []CheckResult{res}
	}
	if IsPendingConfig(def) {
		res := CheckResult{
			CheckID:   def.ID,
			CheckName: def.Name,
			CheckType: def.CheckType,
			Executor:  def.Executor,
			Attempt:   1,
			Verdict:   VerdictPendingConfig,
			Message:   pendingConfigReason(def.CheckType),
			CheckedAt: r.now(),
		}
		return EvaluateAttempts([]CheckResult{res}, def.PassThresholdPercent), []CheckResult{res}
	}
	if def.Executor != ExecutorPlatform || (def.CheckType != CheckTypeHTTP && def.CheckType != CheckTypeTCP) {
		res := CheckResult{
			CheckID:   def.ID,
			CheckName: def.Name,
			CheckType: def.CheckType,
			Executor:  def.Executor,
			Attempt:   1,
			Verdict:   VerdictFailed,
			Message:   "平台侧执行器仅支持 platform 类型的 http/tcp 检查",
			CheckedAt: r.now(),
		}
		return EvaluateAttempts([]CheckResult{res}, def.PassThresholdPercent), []CheckResult{res}
	}

	if def.StartupDelaySeconds > 0 {
		if err := r.sleep(ctx, time.Duration(def.StartupDelaySeconds)*time.Second); err != nil {
			res := CheckResult{
				CheckID:   def.ID,
				CheckName: def.Name,
				CheckType: def.CheckType,
				Executor:  def.Executor,
				Attempt:   1,
				Verdict:   VerdictTimeout,
				Message:   "启动等待阶段超时或已取消",
				CheckedAt: r.now(),
			}
			return EvaluateAttempts([]CheckResult{res}, def.PassThresholdPercent), []CheckResult{res}
		}
	}

	results := make([]CheckResult, 0, def.Attempts)
	for attempt := 1; attempt <= def.Attempts; attempt++ {
		if attempt > 1 && def.IntervalSeconds > 0 {
			if err := r.sleep(ctx, time.Duration(def.IntervalSeconds)*time.Second); err != nil {
				results = append(results, CheckResult{
					CheckID:   def.ID,
					CheckName: def.Name,
					CheckType: def.CheckType,
					Executor:  def.Executor,
					Attempt:   attempt,
					Verdict:   VerdictTimeout,
					Message:   "检查间隔等待超时或已取消",
					CheckedAt: r.now(),
				})
				break
			}
		}
		results = append(results, r.ExecuteAttempt(ctx, def, attempt))
	}
	return EvaluateAttempts(results, def.PassThresholdPercent), results
}

// ExecuteAttempt runs a single HTTP or TCP check attempt from the platform side.
func (r *PlatformRunner) ExecuteAttempt(ctx context.Context, def CheckDefinition, attempt int) CheckResult {
	if attempt < 1 {
		attempt = 1
	}
	timeout := time.Duration(def.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	switch def.CheckType {
	case CheckTypeHTTP:
		return r.runHTTP(attemptCtx, def, attempt, timeout)
	case CheckTypeTCP:
		return r.runTCP(attemptCtx, def, attempt, timeout)
	default:
		return CheckResult{
			CheckID:   def.ID,
			CheckName: def.Name,
			CheckType: def.CheckType,
			Executor:  def.Executor,
			Attempt:   attempt,
			Verdict:   VerdictFailed,
			Message:   "平台侧不支持的检查类型: " + def.CheckType,
			CheckedAt: r.now(),
		}
	}
}

func (r *PlatformRunner) safeDialContext(timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: timeout}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("目标地址格式不合法: %w", err)
		}
		// Validate target address right before dial to prevent DNS rebinding bypass.
		if err := r.policyCheck(ctx, "http://"+net.JoinHostPort(host, port)); err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("无法解析目标地址: %s", host)
		}
		var firstErr error
		for _, ipAddr := range ips {
			target := net.JoinHostPort(ipAddr.IP.String(), port)
			if err := r.policyCheck(ctx, "http://"+target); err != nil {
				return nil, err
			}
			conn, dialErr := dialer.DialContext(ctx, network, target)
			if dialErr == nil {
				return conn, nil
			}
			if firstErr == nil {
				firstErr = dialErr
			}
		}
		return nil, firstErr
	}
}

func (r *PlatformRunner) runHTTP(ctx context.Context, def CheckDefinition, attempt int, timeout time.Duration) CheckResult {
	start := r.now()
	res := CheckResult{
		CheckID:   def.ID,
		CheckName: def.Name,
		CheckType: CheckTypeHTTP,
		Executor:  ExecutorPlatform,
		Attempt:   attempt,
		Detail:    map[string]any{"method": def.Config.Method, "url": def.Config.URL},
	}
	if u, err := url.Parse(def.Config.URL); err == nil {
		res.TargetHost = u.Host
	}
	if err := r.policyCheck(ctx, def.Config.URL); err != nil {
		res.Verdict = VerdictFailed
		res.DurationMS = time.Since(start).Milliseconds()
		res.Message = "出站地址防护拦截: " + err.Error()
		res.CheckedAt = r.now()
		return res
	}

	var client *http.Client
	if r != nil && r.PolicyCheck != nil {
		tr := &http.Transport{
			Proxy:               nil,
			DialContext:         r.safeDialContext(timeout),
			ForceAttemptHTTP2:   false,
			DisableKeepAlives:   true,
			TLSHandshakeTimeout: timeout,
		}
		defer tr.CloseIdleConnections()
		client = outbound.NewClient(nil, serviceCheckPurpose, timeout, outbound.WithCustomTransport(tr))
	} else {
		client = outbound.NewClient(nil, serviceCheckPurpose, timeout, outbound.WithDisableKeepAlives(true))
		if tr, ok := client.Transport.(*http.Transport); ok {
			defer tr.CloseIdleConnections()
		}
	}

	req, err := http.NewRequestWithContext(ctx, def.Config.Method, def.Config.URL, nil)
	if err != nil {
		res.Verdict = VerdictFailed
		res.DurationMS = time.Since(start).Milliseconds()
		res.Message = "构造 HTTP 请求失败: " + err.Error()
		res.CheckedAt = r.now()
		return res
	}
	for k, v := range def.Config.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}

	resp, err := client.Do(req)
	res.DurationMS = time.Since(start).Milliseconds()
	res.CheckedAt = r.now()
	if err != nil {
		if errors.Is(err, outbound.ErrDenied) || errors.Is(err, outbound.ErrRedirect) {
			res.Verdict = VerdictFailed
			res.Message = "出站地址防护拦截: " + err.Error()
		} else if isTimeoutErr(ctx, err) {
			res.Verdict = VerdictTimeout
			res.Message = "HTTP 检查超时: " + err.Error()
		} else {
			res.Verdict = VerdictFailed
			res.Message = "HTTP 请求失败: " + err.Error()
		}
		return res
	}
	defer resp.Body.Close()

	res.StatusCode = resp.StatusCode
	res.Detail["statusCode"] = resp.StatusCode
	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxHTTPCheckBodyBytes))
	if readErr != nil {
		if isTimeoutErr(ctx, readErr) {
			res.Verdict = VerdictTimeout
			res.Message = "读取 HTTP 响应超时: " + readErr.Error()
		} else {
			res.Verdict = VerdictFailed
			res.Message = "读取 HTTP 响应失败: " + readErr.Error()
		}
		return res
	}

	if resp.StatusCode < def.Config.ExpectStatusMin || resp.StatusCode > def.Config.ExpectStatusMax {
		res.Verdict = VerdictFailed
		res.Message = fmt.Sprintf("HTTP 状态码 %d 不在期望范围 [%d, %d]", resp.StatusCode, def.Config.ExpectStatusMin, def.Config.ExpectStatusMax)
		return res
	}
	if def.Config.ExpectBodyContains != "" && !strings.Contains(string(bodyBytes), def.Config.ExpectBodyContains) {
		res.Verdict = VerdictFailed
		res.Message = "HTTP 响应体未包含期望内容"
		return res
	}
	res.Verdict = VerdictPassed
	res.Message = fmt.Sprintf("HTTP %d 正常（%dms）", resp.StatusCode, res.DurationMS)
	return res
}

func (r *PlatformRunner) runTCP(ctx context.Context, def CheckDefinition, attempt int, timeout time.Duration) CheckResult {
	start := r.now()
	targetAddr := net.JoinHostPort(def.Config.Host, strconv.Itoa(def.Config.Port))
	res := CheckResult{
		CheckID:    def.ID,
		CheckName:  def.Name,
		CheckType:  CheckTypeTCP,
		Executor:   ExecutorPlatform,
		TargetHost: targetAddr,
		Attempt:    attempt,
		Detail:     map[string]any{"host": def.Config.Host, "port": def.Config.Port},
	}

	if err := r.policyCheck(ctx, "http://"+targetAddr); err != nil {
		res.Verdict = VerdictFailed
		res.DurationMS = time.Since(start).Milliseconds()
		res.Message = "出站地址防护拦截: " + err.Error()
		res.CheckedAt = r.now()
		return res
	}

	conn, err := r.safeDialContext(timeout)(ctx, "tcp", targetAddr)
	res.DurationMS = time.Since(start).Milliseconds()
	res.CheckedAt = r.now()
	if err != nil {
		if isTimeoutErr(ctx, err) {
			res.Verdict = VerdictTimeout
			res.Message = "TCP 连接超时: " + err.Error()
		} else {
			res.Verdict = VerdictFailed
			res.Message = "TCP 连接失败: " + err.Error()
		}
		return res
	}
	_ = conn.Close()
	res.Verdict = VerdictPassed
	res.Message = fmt.Sprintf("TCP %s 连通（%dms）", targetAddr, res.DurationMS)
	return res
}

func isTimeoutErr(ctx context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
