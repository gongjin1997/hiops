package server

import (
	"errors"
	"net"
	"net/http"
	"os"
	"strconv"

	"hiops/internal/core"
)

// meta 是没登录也能看的：第一次登录要告诉人初始密码在哪。
func (s *Server) meta(*call) (any, error) {
	settings, err := s.core.Settings()
	_, first := os.Stat(s.core.InitialPasswordFile())
	out := map[string]any{"site": settings.Site}
	if first == nil {
		out["passwordFile"] = s.core.InitialPasswordFile()
	}
	return out, err
}

func (s *Server) login(c *call) (any, error) {
	var in struct{ Username, Password string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	token, user, err := s.core.Login(in.Username, in.Password)
	if err != nil {
		var e *core.Error
		if errors.As(err, &e) {
			s.core.Record(in.Username, "登录失败", clientIP(c.Request), e.Text)
		}
		return nil, err
	}
	s.setCookie(c.w, token, 365*24*3600) // 关掉浏览器再打开不用重新登录，多久不用算过期由平台定
	s.core.Record(user.Username, "登录", clientIP(c.Request), "")
	return user, nil
}

func (s *Server) setCookie(w http.ResponseWriter, token string, age int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", HttpOnly: true, Secure: s.opts.Secure,
		SameSite: http.SameSiteStrictMode, MaxAge: age})
}

func (s *Server) logout(c *call) (any, error) {
	s.setCookie(c.w, "", -1)
	if cookie, err := c.Cookie(cookieName); err == nil {
		return nil, s.core.Logout(cookie.Value)
	}
	return nil, nil
}

func clientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return host
}

func (s *Server) me(c *call) (any, error) {
	settings, err1 := s.core.Settings()
	envs, err2 := s.core.Envs()
	return map[string]any{
		"user": c.user, "settings": settings, "envs": envs, "version": s.opts.Version,
		"addresses": s.addresses(), "importDir": s.core.ImportDir(),
	}, errors.Join(err1, err2)
}

// addresses 是机器可能用来找到平台的地址，页面用 127.0.0.1 打开时从里面选。
func (s *Server) addresses() []string {
	scheme := "http"
	if s.opts.Secure {
		scheme = "https"
	}
	out := []string{}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			out = append(out, scheme+"://"+net.JoinHostPort(n.IP.String(), s.opts.Port))
		}
	}
	return out
}

func (s *Server) changePassword(c *call) (any, error) {
	var in struct{ Old, Password string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	if err := s.core.ChangePassword(c.user, in.Old, in.Password, c.token); err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, "改密码", c.user.Username, "")
	return nil, nil
}

func (s *Server) users(*call) (any, error) { return s.core.Users() }

type userInput struct {
	Username string `json:"username"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	Disabled bool   `json:"disabled"`
}

func (s *Server) addUser(c *call) (any, error) {
	var in userInput
	if err := c.read(&in); err != nil {
		return nil, err
	}
	password, err := s.core.AddUser(in.Username, in.Name, in.Role)
	if err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, "新建用户", in.Username, roleTitle(in.Role))
	return map[string]string{"password": password}, nil
}

func roleTitle(role string) string {
	return map[string]string{core.Admin: "管理员", core.Operator: "实施", core.Viewer: "只读"}[role]
}

func (s *Server) updateUser(c *call) (any, error) {
	var in userInput
	id, err := c.id()
	if err != nil {
		return nil, err
	}
	if err := c.read(&in); err != nil {
		return nil, err
	}
	u, err := s.core.UpdateUser(id, in.Name, in.Role, in.Disabled)
	if err != nil {
		return nil, err
	}
	detail := roleTitle(u.Role)
	if u.Disabled {
		detail += "，已停用"
	}
	s.core.Record(c.user.Username, "修改用户", u.Username, detail)
	return u, nil
}

func (s *Server) resetUser(c *call) (any, error) {
	id, err := c.id()
	if err != nil {
		return nil, err
	}
	u, password, err := s.core.ResetPassword(id)
	if err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, "重设密码", u.Username, "")
	return map[string]string{"password": password}, nil
}

func (s *Server) saveSettings(c *call) (any, error) {
	var in core.Settings
	if err := c.read(&in); err != nil {
		return nil, err
	}
	if err := s.core.SaveSettings(in); err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, "修改设置", in.Site, in.Timezone)
	return in, nil
}

func (s *Server) saveEnv(c *call) (any, error) {
	var in struct{ Name string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	id := c.PathValue("id")
	e, err := s.core.SaveEnv(id, in.Name)
	if err != nil {
		return nil, err
	}
	action := "新建环境"
	if id != "" {
		action = "环境改名"
	}
	s.core.Record(c.user.Username, action, e.Name, "")
	return e, nil
}

func (s *Server) deleteEnv(c *call) (any, error) {
	e, err := s.core.DeleteEnv(c.PathValue("id"))
	if err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, "删除环境", e.Name, "")
	return nil, nil
}

func (s *Server) events(c *call) (any, error) {
	before, _ := strconv.ParseInt(c.URL.Query().Get("before"), 10, 64)
	return s.core.Events(c.URL.Query().Get("search"), before, 100)
}
