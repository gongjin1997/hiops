package server

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"hiops/internal/core"
	"hiops/internal/pack"
)

// installRow 是列表里的一行。
type installRow struct {
	ID        string   `json:"id"`
	Env       string   `json:"env"`
	Name      string   `json:"name"`
	Package   string   `json:"package"`
	Title     string   `json:"title"`
	Kind      string   `json:"kind"`
	Version   string   `json:"version"` // 装好的版本，没装成过为空
	Status    string   `json:"status"`
	CheckedAt *int64   `json:"checkedAt"` // 最近一次知道好不好是什么时候，没写检查的为空
	Action    string   `json:"action"`    // 正在做或最近一次做的是什么
	Target    string   `json:"target"`    // 最近一次要装的版本
	Latest    string   `json:"latest"`    // 库里更新的版本，没有为空
	Hosts     []string `json:"hosts"`
	Address   string   `json:"address"`  // 第一个网址
	Outdated  bool     `json:"outdated"` // 取自别的安装的参数，那边已经变了
	CreatedBy string   `json:"createdBy"`
	CreatedAt int64    `json:"createdAt"`
	UpdatedAt int64    `json:"updatedAt"`
	RemovedAt *int64   `json:"removedAt"`
}

// 装好以后，除了核心给的状态，还要看机器在不在、安装包写没写检查，免得把不知道说成正常。
const (
	statusOffline   = "offline"   // 有机器离线，上面的服务现在好不好不知道
	statusInstalled = "installed" // 装好了，安装包没写检查，好不好看不出来
)

// library 是整理好的安装包库：包名 → 各版本，新的在前。
func (s *Server) library() (map[string][]core.Package, error) {
	all, err := s.core.Packages()
	out := map[string][]core.Package{}
	for _, p := range all {
		out[p.Name] = append(out[p.Name], p)
	}
	return out, err
}

func (s *Server) row(i *core.Install, versions []core.Package, hosts map[string]core.Host) (installRow, []core.Output, error) {
	r := installRow{ID: i.ID, Env: i.Env, Name: i.Name, Package: i.Package, Title: i.Package, Kind: pack.Product, Version: i.Version, Status: i.Status(),
		Action: i.Shown().Action, Target: i.Last.Version, Hosts: []string{}, CreatedBy: i.CreatedBy, CreatedAt: i.CreatedAt, UpdatedAt: i.UpdatedAt, RemovedAt: i.RemovedAt}
	if i.Last.CreatedAt > r.UpdatedAt {
		r.UpdatedAt = i.Last.CreatedAt
	}
	if len(versions) > 0 {
		r.Title, r.Kind = versions[0].Spec.Title, versions[0].Spec.Kind
		if i.Version != "" && i.RemovedAt == nil && core.CompareVersions(versions[0].Version, i.Version) > 0 {
			r.Latest = versions[0].Version
		}
	}
	offline := false
	for _, id := range i.Machines() {
		if name := hosts[id].Name; !slices.Contains(r.Hosts, name) {
			r.Hosts = append(r.Hosts, name)
		}
		offline = offline || !hosts[id].Online
	}
	if r.Status == core.StatusOK || r.Status == core.StatusUnhealthy {
		at := slices.IndexFunc(versions, func(p core.Package) bool { return p.Version == i.Version })
		checks := at >= 0 && len(versions[at].Spec.Check) > 0
		if checks {
			if r.CheckedAt = i.Last.FinishedAt; i.Check != nil {
				r.CheckedAt = i.Check.FinishedAt
			}
		}
		switch {
		case offline:
			r.Status = statusOffline
		case !checks:
			r.Status = statusInstalled
		}
	}
	changed, err := s.core.Changed(i)
	if err != nil {
		return r, nil, err
	}
	r.Outdated = len(changed) > 0
	outputs, err := s.core.Outputs(i)
	for _, o := range outputs {
		if r.Address == "" && strings.HasPrefix(o.Value, "http") {
			r.Address = o.Value
		}
	}
	return r, outputs, err
}

func (s *Server) installs(c *call) (any, error) {
	q := c.URL.Query()
	all, err := s.core.Installs(q.Get("env"), q.Get("removed") == "1")
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	hosts, err := s.core.AllHosts(q.Get("env"))
	if err != nil {
		return nil, err
	}
	out := make([]installRow, len(all))
	for i := range all {
		if out[i], _, err = s.row(&all[i], lib[all[i].Package], hosts); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type roleView struct {
	Role  string      `json:"role"`
	Title string      `json:"title"`
	Hosts []hostBrief `json:"hosts"`
}

type hostBrief struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	IP      string `json:"ip"`
	Online  bool   `json:"online"`
	Deleted bool   `json:"deleted"`
}

type sourceView struct {
	Package string   `json:"package"`
	Title   string   `json:"title"`
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Changed []string `json:"changed"` // 那边已经变了、这里还是旧值的参数
}

type userView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Outdated bool   `json:"outdated"`
}

// installDetail 是详情页要的全部内容。
type installDetail struct {
	installRow
	Roles        []roleView        `json:"roles"`
	Params       map[string]string `json:"params"` // 密码不给值，只给空串
	Sources      []sourceView      `json:"sources"`
	Outputs      []core.Output     `json:"outputs"`
	UsedBy       []userView        `json:"usedBy"`
	Versions     []string          `json:"versions"`
	CanCheck     bool              `json:"canCheck"`
	CanUninstall bool              `json:"canUninstall"` // 安装包写了卸载步骤
	CanBack      bool              `json:"canBack"`      // 上次没做完，能改回装好时的样子
	Last         string            `json:"last"`         // 最近一次改动，改的时候带回来，免得盖掉别人刚改的
	Run          *core.Run         `json:"run"`
	Runs         []core.Run        `json:"runs"`
}

func (s *Server) install(c *call) (any, error) { return s.detail(c.PathValue("id")) }

func (s *Server) detail(id string) (*installDetail, error) {
	i, err := s.core.Install(id)
	if err != nil {
		return nil, err
	}
	lib, err := s.library()
	if err != nil {
		return nil, err
	}
	hosts, err := s.core.AllHosts(i.Env)
	if err != nil {
		return nil, err
	}
	d := &installDetail{Params: map[string]string{}, Sources: []sourceView{}, UsedBy: []userView{}, Versions: []string{}, Roles: []roleView{}}
	if d.installRow, d.Outputs, err = s.row(i, lib[i.Package], hosts); err != nil {
		return nil, err
	}
	now := i.Current()
	var spec *pack.Spec
	for _, p := range lib[i.Package] {
		d.Versions = append(d.Versions, p.Version)
		if p.Version == now.Version {
			spec = p.Spec
		}
	}
	if spec != nil {
		d.CanCheck, d.CanUninstall = len(spec.Check) > 0, len(spec.Uninstall) > 0
		for _, r := range spec.Hosts {
			v := roleView{Role: r.Role, Title: r.Title, Hosts: []hostBrief{}}
			for _, id := range now.Hosts[r.Role] {
				h := hosts[id]
				v.Hosts = append(v.Hosts, hostBrief{h.ID, h.Name, h.IP, h.Online, h.Deleted})
			}
			d.Roles = append(d.Roles, v)
		}
	}
	for name, value := range now.Params {
		if spec != nil {
			if p := spec.Param(name); p == nil || p.Type == pack.TypePassword {
				value = ""
			}
		} else {
			value = "" // 不知道哪些是密码，都不给
		}
		d.Params[name] = value
	}
	changed, err := s.core.Changed(i)
	if err != nil {
		return nil, err
	}
	for pkg, id := range now.Sources {
		v := sourceView{Package: pkg, Title: pkg, ID: id, Changed: append([]string{}, changed[pkg]...)}
		if src, err := s.core.Install(id); err == nil {
			v.Name = src.Name
		}
		if len(lib[pkg]) > 0 {
			v.Title = lib[pkg][0].Spec.Title
		}
		d.Sources = append(d.Sources, v)
	}
	slices.SortFunc(d.Sources, func(a, b sourceView) int { return strings.Compare(a.Package, b.Package) })
	d.CanBack, d.Last = i.CanBack() && slices.Contains(d.Versions, i.Version), i.Last.ID
	users, err := s.core.UsedBy(i)
	if err != nil {
		return nil, err
	}
	for j := range users {
		changed, err := s.core.Changed(&users[j])
		if err != nil {
			return nil, err
		}
		d.UsedBy = append(d.UsedBy, userView{users[j].ID, users[j].Name, len(changed) > 0})
	}
	if d.Run, err = s.core.Run(i.Shown().ID); err != nil {
		return nil, err
	}
	d.Runs, err = s.core.Runs(id)
	return d, err
}

func (s *Server) createInstall(c *call) (any, error) {
	var in core.Request
	if err := c.read(&in); err != nil {
		return nil, err
	}
	i, err := s.core.Create(in, c.user.Username)
	return s.acted(c, i, err)
}

func (s *Server) changeInstall(c *call) (any, error) {
	var in core.Request
	if err := c.read(&in); err != nil {
		return nil, err
	}
	i, err := s.core.Change(c.PathValue("id"), in, c.user.Username)
	return s.acted(c, i, err)
}

func (s *Server) checkInstall(c *call) (any, error) {
	i, err := s.core.Check(c.PathValue("id"), c.user.Username)
	return s.acted(c, i, err)
}

func (s *Server) uninstall(c *call) (any, error) {
	var in struct{ SkipOffline bool }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	i, err := s.core.Uninstall(c.PathValue("id"), in.SkipOffline, c.user.Username)
	return s.acted(c, i, err)
}

// acted 记下开始了一次执行。
func (s *Server) acted(c *call, i *core.Install, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	r := i.Shown()
	detail := i.Package + " " + r.Version
	if r.OldVersion != "" && r.OldVersion != r.Version {
		detail = fmt.Sprintf("%s %s → %s", i.Package, r.OldVersion, r.Version)
	}
	s.core.Record(c.user.Username, core.ActionTitle(r.Action), i.Name, detail)
	return map[string]string{"id": i.ID}, nil
}

func (s *Server) renameInstall(c *call) (any, error) {
	var in struct{ Name string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	old, err := s.core.Install(c.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if err := s.core.Rename(old.ID, in.Name); err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, "安装改名", in.Name, "原来叫 "+old.Name)
	return nil, nil
}

func (s *Server) forgetInstall(c *call) (any, error) {
	i, err := s.core.Forget(c.PathValue("id"))
	if err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, "只删记录", i.Name, "机器上的东西没动")
	return nil, nil
}

func (s *Server) secret(c *call) (any, error) {
	var in struct{ Name string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	i, value, err := s.core.Secret(c.PathValue("id"), in.Name)
	if err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, "查看密码", i.Name, in.Name)
	return map[string]string{"value": value}, nil
}

func (s *Server) run(c *call) (any, error) { return s.core.Run(c.PathValue("id")) }

func (s *Server) controlRun(c *call) (any, error) {
	do := map[string]struct {
		title string
		f     func(string) (*core.Install, *core.Run, error)
	}{"retry": {"重试", s.core.Retry}, "skip": {"跳过失败的步骤", s.core.Skip}, "stop": {"停止", s.core.Stop}}[c.PathValue("do")]
	if do.f == nil {
		return nil, &core.Error{Status: http.StatusNotFound, Text: "没有这个操作"}
	}
	i, r, err := do.f(c.PathValue("id"))
	if err != nil {
		return nil, err
	}
	s.core.Record(c.user.Username, do.title, i.Name, core.ActionTitle(r.Action)+" "+r.Version)
	return nil, nil
}

func (s *Server) taskLog(c *call) (any, error) {
	id, err := c.id()
	if err != nil {
		return nil, err
	}
	from, _ := strconv.ParseInt(c.URL.Query().Get("from"), 10, 64)
	attempt, _ := strconv.Atoi(c.URL.Query().Get("attempt"))
	return s.core.ReadLog(id, attempt, from)
}

var colors = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// downloadLog 下载整份日志，换颜色的控制符去掉。页面上只放得下最后一段时用。
func (s *Server) downloadLog(c *call) (any, error) {
	id, err := c.id()
	if err != nil {
		return nil, err
	}
	attempt, _ := strconv.Atoi(c.URL.Query().Get("attempt"))
	f, err := s.core.OpenLog(id, attempt)
	if err != nil {
		return nil, err
	}
	var data []byte
	if f != nil {
		defer f.Close()
		if data, err = io.ReadAll(f); err != nil {
			return nil, err
		}
	}
	c.w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="log-%d.txt"`, id))
	c.w.Write(colors.ReplaceAll(data, nil))
	return sent, nil
}

// export 导出交付清单：装了什么、在哪、怎么访问。密码不导出。
func (s *Server) export(c *call) (any, error) {
	env := c.URL.Query().Get("env")
	all, err1 := s.core.Installs(env, false)
	hosts, err2 := s.core.AllHosts(env)
	lib, err3 := s.library()
	settings, err4 := s.core.Settings()
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return nil, err
	}
	zone, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		return nil, err
	}
	rows := [][]string{{"名称", "软件", "版本", "状态", "机器", "访问信息", "安装人", "安装时间"}}
	status := map[string]string{core.StatusRunning: "执行中", core.StatusOK: "正常", core.StatusUnhealthy: "检查没过", core.StatusFailed: "没做完",
		statusOffline: "有机器离线", statusInstalled: "已装好"}
	for i := range all {
		r, outputs, err := s.row(&all[i], lib[all[i].Package], hosts)
		if err != nil {
			return nil, err
		}
		var machines, info []string
		for _, id := range all[i].Machines() {
			machines = append(machines, hosts[id].Name+" "+hosts[id].IP)
		}
		for _, o := range outputs {
			if o.Secret {
				o.Value = "（密码，在平台上看）"
			}
			info = append(info, o.Title+"："+o.Value)
		}
		rows = append(rows, []string{r.Name, r.Title, r.Version, status[r.Status], strings.Join(machines, "\n"), strings.Join(info, "\n"),
			r.CreatedBy, time.UnixMilli(r.CreatedAt).In(zone).Format("2006-01-02 15:04")})
	}
	c.w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	c.w.Header().Set("Content-Disposition", `attachment; filename="installs.csv"`)
	io.WriteString(c.w, "\ufeff") // Excel 靠它认出是 UTF-8
	w := csv.NewWriter(c.w)
	for _, row := range rows {
		for i, v := range row {
			if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
				row[i] = "'" + v // 免得被表格软件当公式执行
			}
		}
		w.Write(row)
	}
	w.Flush()
	return sent, nil
}
