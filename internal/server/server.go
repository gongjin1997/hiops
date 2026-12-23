// Package server 是平台的网页接口和节点程序接口。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"

	"hiops/internal/agent"
	"hiops/internal/core"
	"hiops/internal/web"
)

const cookieName = "hiops_session"

// Options 是启动时定下的事。
type Options struct {
	Version string
	Secure  bool     // 用 HTTPS 提供服务
	Pin     string   // 证书公钥的 SHA-256，自签证书时机器靠它认平台
	Port    string   // 监听的端口，用来拼给机器用的地址
	BinDirs []string // 找其他架构节点程序的目录
	Self    string   // 本程序的路径，同架构的机器直接用它当节点程序
}

// Server 处理全部请求。
type Server struct {
	core *core.Core
	opts Options
	bins map[string]binary
	mux  *http.ServeMux
}

type binary struct{ path, sum string }

// New 建好全部路由。
func New(c *core.Core, o Options) (*Server, error) {
	s := &Server{core: c, opts: o, bins: map[string]binary{}, mux: http.NewServeMux()}
	for _, arch := range []string{"amd64", "arm64"} {
		var candidates []string
		if arch == runtime.GOARCH && o.Self != "" {
			candidates = append(candidates, o.Self)
		}
		for _, dir := range o.BinDirs {
			candidates = append(candidates, filepath.Join(dir, "hiops-linux-"+arch))
		}
		for _, path := range candidates {
			if _, err := os.Stat(path); err != nil {
				continue
			}
			sum, err := agent.FileSum(path)
			if err != nil {
				return nil, err
			}
			s.bins[arch] = binary{path, sum}
			break
		}
	}
	s.routes()
	return s, nil
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "hiops ok\n") })
	s.public("GET /api/meta", s.meta)
	s.public("POST /api/login", s.login)
	s.public("POST /api/logout", s.logout)
	s.api("GET /api/me", core.Viewer, s.me)
	s.api("POST /api/me/password", core.Viewer, s.changePassword)

	s.api("GET /api/hosts", core.Viewer, s.hosts)
	s.api("GET /api/hosts/{id}", core.Viewer, s.host)
	s.api("POST /api/hosts/join", core.Operator, s.joinToken)
	s.api("POST /api/hosts/ssh", core.Operator, s.joinOverSSH)
	s.api("PUT /api/hosts/{id}", core.Operator, s.updateHost)
	s.api("DELETE /api/hosts/{id}", core.Operator, s.deleteHost)

	s.api("GET /api/packages", core.Viewer, s.packages)
	s.api("POST /api/packages", core.Operator, s.upload)
	s.api("GET /api/packages/{name}/{version}/download", core.Operator, s.downloadPackage)
	s.api("DELETE /api/packages/{name}/{version}", core.Operator, s.deletePackage)
	s.api("GET /api/incoming", core.Operator, s.incoming)
	s.api("POST /api/incoming", core.Operator, s.importIncoming)
	s.api("POST /api/sample", core.Operator, s.addSample)

	s.api("GET /api/installs", core.Viewer, s.installs)
	s.api("POST /api/installs", core.Operator, s.createInstall)
	s.api("GET /api/installs/{id}", core.Viewer, s.install)
	s.api("PUT /api/installs/{id}", core.Operator, s.changeInstall)
	s.api("PUT /api/installs/{id}/name", core.Operator, s.renameInstall)
	s.api("POST /api/installs/{id}/check", core.Operator, s.checkInstall)
	s.api("POST /api/installs/{id}/uninstall", core.Operator, s.uninstall)
	s.api("POST /api/installs/{id}/secret", core.Operator, s.secret)
	s.api("DELETE /api/installs/{id}", core.Operator, s.forgetInstall)
	s.api("GET /api/runs/{id}", core.Viewer, s.run)
	s.api("POST /api/runs/{id}/{do}", core.Operator, s.controlRun)
	s.api("GET /api/tasks/{id}/log", core.Viewer, s.taskLog)
	s.api("GET /api/tasks/{id}/log.txt", core.Viewer, s.downloadLog)
	s.api("GET /api/export.csv", core.Viewer, s.export)

	s.api("GET /api/events", core.Viewer, s.events)
	s.api("PUT /api/settings", core.Admin, s.saveSettings)
	s.api("POST /api/envs", core.Admin, s.saveEnv)
	s.api("PUT /api/envs/{id}", core.Admin, s.saveEnv)
	s.api("DELETE /api/envs/{id}", core.Admin, s.deleteEnv)
	s.api("GET /api/users", core.Admin, s.users)
	s.api("POST /api/users", core.Admin, s.addUser)
	s.api("PUT /api/users/{id}", core.Admin, s.updateUser)
	s.api("POST /api/users/{id}/reset", core.Admin, s.resetUser)

	s.mux.HandleFunc("GET /join/{token}", s.joinScript)
	s.mux.HandleFunc("GET /agent/bin/{arch}", s.agentBinary)
	s.agent("POST /agent/join", s.agentJoin)
	s.agent("POST /agent/poll", s.agentPoll)
	s.agent("POST /agent/tasks/{id}/log", s.agentLog)
	s.agent("POST /agent/tasks/{id}/done", s.agentDone)
	s.agent("GET /agent/files/{sum}", s.agentFile)

	s.mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, &core.Error{Status: http.StatusNotFound, Text: "没有这个接口，刷新页面再试"})
	})
	s.mux.Handle("/", web.Handler())
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		switch v := recover(); v {
		case nil:
		case http.ErrAbortHandler: // 下载到一半出错，交给下面断开连接，浏览器才知道没下完
			panic(v)
		default:
			log.Printf("%s %s 崩溃：%v\n%s", r.Method, r.URL.Path, v, debug.Stack())
			fail(w, errors.New("panic"))
		}
	}()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	s.mux.ServeHTTP(w, r)
}

// call 是一次页面请求。
type call struct {
	*http.Request
	w     http.ResponseWriter
	user  *core.User
	token string
}

// sent 表示处理函数已经自己写了响应。
var sent = new(int)

func (s *Server) public(pattern string, f func(*call) (any, error)) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		s.answer(&call{Request: r, w: w}, f)
	})
}

// api 注册要登录的接口，role 是最低要的角色。
func (s *Server) api(pattern, role string, f func(*call) (any, error)) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		c := &call{Request: r, w: w}
		if cookie, err := r.Cookie(cookieName); err == nil {
			c.token = cookie.Value
		}
		var err error
		if c.user, err = s.core.Session(c.token); err != nil {
			fail(w, err)
			return
		}
		switch path := r.URL.Path; {
		case c.user == nil:
			fail(w, &core.Error{Status: http.StatusUnauthorized, Text: "还没登录，或者登录已过期"})
			return
		case c.user.MustChange && path != "/api/me" && path != "/api/me/password":
			fail(w, &core.Error{Status: http.StatusForbidden, Text: "请先改掉初始密码"})
			return
		case !c.user.Can(role):
			fail(w, &core.Error{Status: http.StatusForbidden, Text: "你的角色不能做这个操作，请找管理员"})
			return
		}
		s.answer(c, f)
	})
}

func (s *Server) answer(c *call, f func(*call) (any, error)) {
	// 别的网站带不上这个头，借用户的登录状态乱点就行不通。
	if c.Method != http.MethodGet && c.Header.Get("X-Hiops") == "" {
		fail(c.w, &core.Error{Status: http.StatusForbidden, Text: "请求缺少 X-Hiops 头"})
		return
	}
	c.w.Header().Set("Cache-Control", "no-store")
	v, err := f(c)
	switch {
	case err != nil:
		if c.Context().Err() == nil {
			fail(c.w, err)
		}
	case v != sent:
		reply(c.w, http.StatusOK, v)
	}
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v == nil {
		v = struct{}{}
	}
	json.NewEncoder(w).Encode(v)
}

// fail 把错误告诉调用方。不是给用户看的错误只记日志，页面上给编号方便对。
func fail(w http.ResponseWriter, err error) {
	var e *core.Error
	var exists *core.ErrExists
	switch {
	case errors.As(err, &e):
		reply(w, e.Status, map[string]string{"error": e.Text, "field": e.Field, "code": e.Code})
	case errors.As(err, &exists):
		reply(w, http.StatusConflict, map[string]string{"error": exists.Error(), "code": "exists"})
	default:
		id := core.NewID()
		log.Printf("内部错误 %s：%v", id, err)
		reply(w, http.StatusInternalServerError, map[string]string{"error": "平台出错了，请把编号 " + id + " 发给管理员查日志"})
	}
}

func (c *call) read(v any) error {
	d := json.NewDecoder(http.MaxBytesReader(c.w, c.Body, 4<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil && err != io.EOF {
		return core.Bad("请求内容不对：%v", err)
	}
	return nil
}

func (c *call) id() (int64, error) {
	var id int64
	if _, err := fmt.Sscan(c.PathValue("id"), &id); err != nil {
		return 0, core.Bad("编号不对")
	}
	return id, nil
}

const patrolEvery = 10 * time.Minute

// patrol 隔一会儿把装好的服务检查一遍，服务自己挂了页面上也看得到。
func (s *Server) patrol(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := s.core.Patrol(patrolEvery); err != nil && ctx.Err() == nil {
				log.Printf("自动检查没做成：%v", err)
			}
		}
	}
}

// Serve 开始监听，ctx 结束时停下。
func (s *Server) Serve(ctx context.Context, addr, cert, key string) error {
	h := &http.Server{Addr: addr, Handler: s, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	// 不等手上的请求：机器问活的请求会挂着，断了它们自己会重连。
	defer context.AfterFunc(ctx, func() { h.Close() })()
	go s.patrol(ctx)
	var err error
	if cert != "" {
		err = h.ListenAndServeTLS(cert, key)
	} else {
		err = h.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
