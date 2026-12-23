package server

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hiops/internal/core"
)

type hostView struct {
	core.Host
	Installs []core.OnHost `json:"installs"`
}

func (s *Server) hosts(c *call) (any, error) {
	all, err := s.core.Hosts(c.URL.Query().Get("env"))
	if err != nil {
		return nil, err
	}
	out := make([]hostView, len(all))
	for i, h := range all {
		out[i].Host = h
		if out[i].Installs, err = s.core.InstallsOn(h.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// hostDetail 是主机详情页要的全部内容。
type hostDetail struct {
	hostView
	Software []installRow   `json:"software"` // 装在上面的，带状态
	Runs     []core.HostRun `json:"runs"`
}

const hostRuns = 100 // 详情页上列多少次

func (s *Server) host(c *call) (any, error) {
	h, err := s.core.Host(c.PathValue("id"))
	if err != nil {
		return nil, err
	}
	d := &hostDetail{hostView: hostView{Host: *h}, Software: []installRow{}}
	if d.Installs, err = s.core.InstallsOn(h.ID); err != nil {
		return nil, err
	}
	if d.Runs, err = s.core.RunsOn(h.ID, hostRuns); err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	hosts, err := s.core.AllHosts()
	if err != nil {
		return nil, err
	}
	for _, on := range d.Installs {
		i, err := s.core.Install(on.ID)
		if err != nil {
			return nil, err
		}
		row, _, err := s.row(i, lib[i.Package], hosts)
		if err != nil {
			return nil, err
		}
		d.Software = append(d.Software, row)
	}
	return d, nil
}

func (s *Server) joinToken(c *call) (any, error) {
	var in struct{ Env string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	token, err := s.core.JoinToken(in.Env, c.user.Username)
	return map[string]string{"token": token}, err
}

func (s *Server) updateHost(c *call) (any, error) {
	var in struct{ Env, Name, IP string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	h, moved, err := s.core.UpdateHost(c.PathValue("id"), in.Env, in.Name, in.IP)
	if err != nil {
		return nil, err
	}
	detail := h.IP
	if moved != "" {
		detail += "，换到环境“" + moved + "”"
	}
	s.core.Record(c.user.Username, "修改主机", h.Name, detail)
	return h, nil
}

func (s *Server) deleteHost(c *call) (any, error) {
	h, err := s.core.DeleteHost(c.PathValue("id"))
	if err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, "删除主机", h.Name, h.IP)
	return nil, nil
}

// joinOverSSH 登录一台机器把它接进来。密码只在这一次用，不存。多台时页面一台一台地调。
func (s *Server) joinOverSSH(c *call) (any, error) {
	var in struct {
		Env      string
		Server   string // 机器访问平台用的地址
		Address  string // 主机，可以带 :端口
		User     string
		Password string
		Key      string
	}
	if err := c.read(&in); err != nil {
		return nil, err
	}
	if u, err := url.Parse(in.Server); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, core.BadField("server", "平台地址写成 http://IP:端口")
	}
	host, port := in.Address, "22"
	if h, p, err := net.SplitHostPort(in.Address); err == nil {
		host, port = h, p
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strings.TrimSpace(host) == "" {
		return nil, core.BadField("address", "机器地址不对：%s", in.Address)
	}
	if in.User == "" || in.Password == "" && in.Key == "" {
		return nil, core.BadField("user", "填用户名，密码和私钥至少填一个")
	}
	token, err := s.core.JoinToken(in.Env, c.user.Username)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Context(), 3*time.Minute)
	defer cancel()
	j := sshJoin{address: net.JoinHostPort(strings.Trim(host, "[]"), port), user: in.User, password: in.Password, key: in.Key, server: strings.TrimRight(in.Server, "/"), token: token, pin: s.opts.Pin, bins: s.bins}
	out, err := j.do(ctx)
	if err != nil {
		text := err.Error()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			text = "超过 3 分钟没做完：" + text
		}
		return nil, core.Bad("%s", text)
	}
	return map[string]string{"output": out}, nil
}
