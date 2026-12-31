package observe

import (
	"bytes"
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

	"hiops/internal/agentproto"
	"hiops/internal/outbound"
)

// PlatformRunner executes platform-side HTTP and TCP service checks with outbound SSRF protection.
type PlatformRunner struct {
	// Sleep waits for startup delay or retry interval; defaults to context-aware timer.
	Sleep func(ctx context.Context, d time.Duration) error
}

var serviceCheckPurpose = outbound.Purpose{
	Name:         "service-check",
	UserSupplied: true,
}

// DefaultPlatformRunner returns a PlatformRunner configured with production strict user-supplied SSRF protection.
func DefaultPlatformRunner() *PlatformRunner {
	return &PlatformRunner{Sleep: contextSleep}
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

func (r *PlatformRunner) sleep(ctx context.Context, d time.Duration) error {
	if r != nil && r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	return contextSleep(ctx, d)
}

func (d *CheckDefinition) result(attempt int, verdict, message string, at time.Time) CheckResult {
	return CheckResult{CheckID: d.ID, CheckName: d.Name, CheckType: d.CheckType, Executor: d.Executor,
		Attempt: attempt, Verdict: verdict, Message: message, CheckedAt: at}
}

// Execute runs all configured attempts for a platform-side check definition and evaluates the final verdict.
func (r *PlatformRunner) Execute(ctx context.Context, def CheckDefinition) (CheckEvaluation, []CheckResult) {
	finish := func(verdict, message string) (CheckEvaluation, []CheckResult) {
		items := []CheckResult{def.result(1, verdict, message, time.Now())}
		return EvaluateAttempts(items, def.PassThresholdPercent), items
	}
	if err := ValidateCheck(&def, true).Err(); err != nil {
		return finish(VerdictFailed, err.Error())
	}
	if IsPendingConfig(def) {
		return finish(VerdictPendingConfig, pendingConfigReason(def.CheckType))
	}
	if def.Executor != ExecutorPlatform || (def.CheckType != CheckTypeHTTP && def.CheckType != CheckTypeTCP) {
		return finish(VerdictFailed, "平台侧执行器仅支持 platform 类型的 http/tcp 检查")
	}
	if def.StartupDelaySeconds > 0 {
		if err := r.sleep(ctx, time.Duration(def.StartupDelaySeconds)*time.Second); err != nil {
			return finish(VerdictTimeout, "启动等待阶段超时或已取消")
		}
	}

	results := make([]CheckResult, 0, def.Attempts)
	for attempt := 1; attempt <= def.Attempts; attempt++ {
		if attempt > 1 && def.IntervalSeconds > 0 {
			if err := r.sleep(ctx, time.Duration(def.IntervalSeconds)*time.Second); err != nil {
				results = append(results, def.result(attempt, VerdictTimeout, "检查间隔等待超时或已取消", time.Now()))
				break
			}
		}
		results = append(results, r.ExecuteAttempt(ctx, def, attempt))
	}
	return EvaluateAttempts(results, def.PassThresholdPercent), results
}

// ExecuteAttempt runs a single HTTP or TCP check attempt from the platform side.
func (r *PlatformRunner) ExecuteAttempt(ctx context.Context, def CheckDefinition, attempt int) CheckResult {
	def.Executor = ExecutorPlatform
	start := time.Now()
	res := def.result(max(attempt, 1), VerdictFailed, "", start)
	timeout := time.Duration(def.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch def.CheckType {
	case CheckTypeHTTP:
		runHTTP(ctx, def.Config, timeout, &res)
	case CheckTypeTCP:
		runTCP(ctx, def.Config, timeout, &res)
	default:
		res.Message = "平台侧不支持的检查类型: " + def.CheckType
	}
	res.CheckedAt = time.Now()
	res.DurationMS = res.CheckedAt.Sub(start).Milliseconds()
	if res.Verdict == VerdictPassed {
		res.Message += fmt.Sprintf("（%dms）", res.DurationMS)
	}
	return res
}

func (res *CheckResult) failed(ctx context.Context, op string, err error) {
	switch {
	case errors.Is(err, outbound.ErrDenied), errors.Is(err, outbound.ErrRedirect):
		res.Message = "出站地址防护拦截: " + err.Error()
	case isTimeoutErr(ctx, err):
		res.Verdict = VerdictTimeout
		res.Message = op + "超时: " + err.Error()
	default:
		res.Message = op + "失败: " + err.Error()
	}
}

func runHTTP(ctx context.Context, cfg CheckConfig, timeout time.Duration, res *CheckResult) {
	res.Detail = map[string]any{"method": cfg.Method, "url": cfg.URL}
	if u, err := url.Parse(cfg.URL); err == nil {
		res.TargetHost = u.Host
	}
	if err := outbound.CheckPurposeURL(ctx, nil, serviceCheckPurpose, cfg.URL); err != nil {
		res.Message = "出站地址防护拦截: " + err.Error()
		return
	}
	req, err := http.NewRequestWithContext(ctx, cfg.Method, cfg.URL, nil)
	if err != nil {
		res.failed(ctx, "构造 HTTP 请求", err)
		return
	}
	for k, v := range cfg.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	client := outbound.NewClient(nil, serviceCheckPurpose, timeout, outbound.WithDisableKeepAlives())
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		res.failed(ctx, "HTTP 请求", err)
		return
	}
	defer resp.Body.Close()
	res.StatusCode = resp.StatusCode
	res.Detail["statusCode"] = resp.StatusCode
	body, err := io.ReadAll(io.LimitReader(resp.Body, agentproto.MaxHTTPCheckBodyBytes))
	switch {
	case err != nil:
		res.failed(ctx, "读取 HTTP 响应", err)
	case resp.StatusCode < cfg.ExpectStatusMin || resp.StatusCode > cfg.ExpectStatusMax:
		res.Message = fmt.Sprintf("HTTP 状态码 %d 不在期望范围 [%d, %d]", resp.StatusCode, cfg.ExpectStatusMin, cfg.ExpectStatusMax)
	case cfg.ExpectBodyContains != "" && !bytes.Contains(body, []byte(cfg.ExpectBodyContains)):
		res.Message = "HTTP 响应体未包含期望内容"
	default:
		res.Verdict = VerdictPassed
		res.Message = fmt.Sprintf("HTTP %d 正常", resp.StatusCode)
	}
}

func runTCP(ctx context.Context, cfg CheckConfig, timeout time.Duration, res *CheckResult) {
	res.TargetHost = net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	res.Detail = map[string]any{"host": cfg.Host, "port": cfg.Port}
	if err := outbound.CheckPurposeURL(ctx, nil, serviceCheckPurpose, "http://"+res.TargetHost); err != nil {
		res.Message = "出站地址防护拦截: " + err.Error()
		return
	}
	conn, err := outbound.DialContext(nil, serviceCheckPurpose, timeout)(ctx, "tcp", res.TargetHost)
	if err != nil {
		res.failed(ctx, "TCP 连接", err)
		return
	}
	_ = conn.Close()
	res.Verdict = VerdictPassed
	res.Message = fmt.Sprintf("TCP %s 连通", res.TargetHost)
}

func isTimeoutErr(ctx context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
