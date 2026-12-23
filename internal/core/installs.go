package core

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"hiops/internal/pack"
)

// Install 是装在机器上的一套东西。Version、Hosts、Params 是最近一次装成功的样子，没装成过时 Version 为空。
type Install struct {
	ID        string
	Env       string
	Name      string
	Package   string
	Version   string
	Hosts     map[string][]string // 角色 → 主机编号
	Params    map[string]string
	Vars      map[string]string // 脚本写出来的值，后面的步骤接着用
	Sources   map[string]string // 参数取自哪个安装：包名 → 安装编号
	CreatedBy string
	CreatedAt int64
	UpdatedAt int64
	RemovedAt *int64
	Last      *Run // 最近一次改动：安装、升级、改设置、回退或卸载
	Check     *Run // 那以后最近做完的一次检查，没有为 nil
	Doing     *Run // 正在做的检查，没有为 nil
}

// 安装的状态，由最近的改动和检查推出来。
const (
	StatusRunning   = "running"   // 正在改动，或者有人点了检查正在做
	StatusOK        = "ok"        // 装好了，最近一次检查也过了
	StatusUnhealthy = "unhealthy" // 装好了，但最近一次检查没过
	StatusFailed    = "failed"    // 最近一次改动没做完
	StatusRemoved   = "removed"   // 已卸载
	StatusForgotten = "forgotten" // 只删了平台上的记录，机器上的东西没动
)

// Status 返回现在的状态。平台自动做的检查不影响它，做完有了结果才算。
func (i *Install) Status() string {
	switch {
	case i.RemovedAt != nil && i.Last.Action == ActionUninstall && i.Last.Status == RunSuccess:
		return StatusRemoved
	case i.RemovedAt != nil:
		return StatusForgotten
	case i.Last.active() || i.Doing != nil && !i.Doing.auto():
		return StatusRunning
	case i.Last.Status != RunSuccess:
		return StatusFailed
	case i.Check != nil && i.Check.Status == RunFailed:
		return StatusUnhealthy
	}
	return StatusOK
}

// Shown 是最该给人看的那次执行：人点的检查、没过的自动检查，都没有就是最近一次改动。
func (i *Install) Shown() *Run {
	switch {
	case i.Doing != nil && !i.Doing.auto():
		return i.Doing
	case i.Check != nil && (!i.Check.auto() || i.Check.Status == RunFailed):
		return i.Check
	}
	return i.Last
}

// State 是一套安装用的版本、机器和参数。
type State struct {
	Version string
	Hosts   map[string][]string
	Params  map[string]string
	Sources map[string]string
	Old     string // 要改成这样时，从哪个版本来
}

// halfway 报告最近一次改动是不是没做完，卸载不算。
func (i *Install) halfway() bool {
	return i.Status() == StatusFailed && i.Last.Action != ActionUninstall
}

func (i *Install) good() State { return State{i.Version, i.Hosts, i.Params, i.Sources, i.Version} }
func (i *Install) wanted() State {
	return State{i.Last.Version, i.Last.Hosts, i.Last.Params, i.Last.Sources, i.Version}
}

// Current 返回机器上现在最可能是的样子：上次没做完时是那次要装成的，否则是装成功的那次。
func (i *Install) Current() State {
	if i.halfway() || i.Version == "" {
		return i.wanted()
	}
	return i.good()
}

// CanBack 报告能不能改回上次装好的样子：装好过，这次改动又没做完，而且真的改了东西。
func (i *Install) CanBack() bool {
	g, w := i.good(), i.wanted()
	return i.halfway() && i.Version != "" && (g.Version != w.Version || !maps.EqualFunc(g.Hosts, w.Hosts, slices.Equal) || !maps.Equal(g.Params, w.Params) || !maps.Equal(g.Sources, w.Sources))
}

// Machines 列出用到的机器，不重复。
func (i *Install) Machines() []string {
	now := i.Current()
	var ids []string
	for _, role := range slices.Sorted(maps.Keys(now.Hosts)) {
		ids = append(ids, now.Hosts[role]...)
	}
	return unique(ids)
}

func (c *Core) scanInstall(scan func(...any) error, i *Install) error {
	var params, vars []byte
	if err := scan(&i.ID, &i.Env, &i.Name, &i.Package, &i.Version, jsonCol{&i.Hosts}, &params, &vars, jsonCol{&i.Sources},
		&i.CreatedBy, &i.CreatedAt, &i.UpdatedAt, &i.RemovedAt); err != nil {
		return err
	}
	return errors.Join(c.unseal(params, &i.Params), c.unseal(vars, &i.Vars))
}

const installColumns = "id, env, name, package, version, hosts, params, vars, sources, created_by, created_at, updated_at, removed_at"

// Installs 列出一个环境里的安装，最近动过的在前。
func (c *Core) Installs(env string, removed bool) ([]Install, error) {
	all, err := list(c.db, c.scanInstall, "SELECT "+installColumns+" FROM installs WHERE env = ? AND (removed_at IS NOT NULL) = ? ORDER BY updated_at DESC, id", env, removed)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if err := c.recent(c.db, &all[i]); err != nil {
			return nil, err
		}
	}
	return all, nil
}

// Install 取一个安装。
func (c *Core) Install(id string) (*Install, error) { return c.install(c.db, id) }

func (c *Core) install(q querier, id string) (*Install, error) {
	var i Install
	err := c.scanInstall(q.QueryRow("SELECT "+installColumns+" FROM installs WHERE id = ?", id).Scan, &i)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing("安装")
	}
	if err != nil {
		return nil, err
	}
	return &i, c.recent(q, &i)
}

// Request 是要装成什么样。没给的机器、参数沿用现在的。
type Request struct {
	Env     string              `json:"env"`
	Name    string              `json:"name"`
	Package string              `json:"package"`
	Version string              `json:"version"`
	Hosts   map[string][]string `json:"hosts"`
	Params  map[string]string   `json:"params"`
	Sources map[string]string   `json:"sources"`
	Like    string              `json:"like"` // 新装时照着哪个以前的安装来，没给的参数和密码用它的
	Back    bool                `json:"back"` // 改回上次装好的样子，别的都不看
	Base    string              `json:"base"` // 填的时候看到的是哪次改动，之后别人又改过就不做
}

const changedByOthers = "你打开这一页以后，有人改过它。刷新页面，看看现在的样子再改"

// Create 新装一套，马上开始执行。
func (c *Core) Create(r Request, user string) (*Install, error) {
	if _, err := c.env(r.Env); err != nil {
		return nil, err
	}
	if r.Name = strings.TrimSpace(r.Name); r.Name == "" || len([]rune(r.Name)) > 50 {
		return nil, BadField("name", "名称 1 到 50 个字")
	}
	p, err := getPackage(c.db, r.Package, r.Version)
	if err != nil {
		return nil, err
	}
	inst := &Install{ID: NewID(), Env: r.Env, Name: r.Name, Package: p.Name, CreatedBy: user, CreatedAt: now(), UpdatedAt: now()}
	if r.Like != "" { // 数据目录往往还在，换了密码就打不开了
		old, err := c.Install(r.Like)
		if err != nil {
			return nil, err
		}
		if old.Package != p.Name || old.Env != r.Env {
			return nil, Bad("以前那套是别的软件，或者在别的环境里")
		}
		inst.Params = old.Current().Params
	}
	want, err := c.resolve(inst, p, r)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	err = c.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec("INSERT INTO installs("+installColumns+") VALUES(?,?,?,?,'','{}',?,?,'{}',?,?,?,NULL) ON CONFLICT DO NOTHING",
			inst.ID, inst.Env, inst.Name, inst.Package, c.seal(want.Params), c.seal(map[string]string{}), user, inst.CreatedAt, inst.UpdatedAt)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return BadField("name", "已经有叫“%s”的安装，换个名字", inst.Name)
		}
		return c.start(tx, inst, p, ActionInstall, want, false, user)
	})
	if err != nil {
		return nil, err
	}
	c.changed()
	return c.Install(inst.ID)
}

// Change 换版本、改机器或改参数，马上开始执行。算升级、回退还是改设置由平台判断。
func (c *Core) Change(id string, r Request, user string) (*Install, error) {
	inst, err := c.Install(id)
	if err != nil {
		return nil, err
	}
	from := inst.Current() // 没给的机器和参数，接着上次填的改
	switch {
	case r.Base != "" && r.Base != inst.Last.ID:
		return nil, Bad(changedByOthers)
	case r.Back && !inst.CanBack():
		return nil, Bad("现在就是上次装好的样子，不用改回去")
	case r.Back:
		r, from = Request{Version: inst.Version}, inst.good()
	case r.Version == "":
		r.Version = from.Version
	}
	p, err := getPackage(c.db, inst.Package, r.Version)
	if err != nil {
		return nil, err
	}
	action, old := inst.next(p.Version)
	if action == ActionRollback && p.Version != inst.Last.Version {
		from = inst.good()
	}
	base := *inst
	base.Hosts, base.Params, base.Sources = from.Hosts, from.Params, from.Sources
	want, err := c.resolve(&base, p, r)
	if err != nil {
		return nil, err
	}
	want.Old = old
	if (action == ActionUpgrade || action == ActionRollback) && len(p.Spec.Upgrade) > 0 {
		for role, ids := range want.Hosts {
			if had, ok := inst.Hosts[role]; ok && !slices.Equal(slices.Sorted(slices.Values(ids)), slices.Sorted(slices.Values(had))) {
				return nil, BadField("hosts."+role, "换版本和换机器要分两次做：新加的机器上什么都没有，没法执行升级步骤")
			}
		}
	}
	return c.act(inst, p, action, want, false, user)
}

// next 判断改成这个版本算做什么、从哪个版本来。没装成过就是重新安装，版本不变是改设置。
func (i *Install) next(version string) (action, old string) {
	if i.Version == "" {
		return ActionInstall, ""
	}
	at, low, high := i.Version, i.Version, i.Version
	if i.halfway() {
		if version == i.Last.Version {
			return i.Last.Action, i.Last.OldVersion // 上次没做完的，从头再做
		}
		// 停在两个版本中间：往上走从低的算起，往回退从高的算起，脚本才不会漏做
		if at = i.Last.Version; CompareVersions(at, i.Version) < 0 {
			low = at
		} else {
			high = at
		}
	}
	switch d := CompareVersions(version, at); {
	case version == at:
		return ActionUpdate, i.Version
	case d < 0:
		return ActionRollback, high
	}
	return ActionUpgrade, low
}

// Check 检查装好的服务。user 为空是平台自动做的。
func (c *Core) Check(id, user string) (*Install, error) {
	inst, err := c.Install(id)
	if err != nil {
		return nil, err
	}
	if inst.Status() == StatusFailed {
		return nil, Bad("上次%s没做完，先重试、改设置或回退", ActionTitle(inst.Last.Action))
	}
	p, err := getPackage(c.db, inst.Package, inst.Version)
	if err != nil {
		return nil, err
	}
	if len(p.Spec.Check) == 0 {
		return nil, Bad("这个安装包没有写检查（check），没法检查")
	}
	now := inst.good()
	return c.act(inst, p, ActionCheck, &now, false, user)
}

// Uninstall 按安装包里写的步骤卸载。skipOffline 时不管离线的机器。
func (c *Core) Uninstall(id string, skipOffline bool, user string) (*Install, error) {
	inst, err := c.Install(id)
	if err != nil {
		return nil, err
	}
	now := inst.Current() // 装到一半的也要清
	p, err := getPackage(c.db, inst.Package, now.Version)
	if err != nil {
		return nil, err
	}
	return c.act(inst, p, ActionUninstall, &now, skipOffline, user)
}

// act 开始一次执行。seen 是作决定时看到的样子，这会儿已经变了就不做。
func (c *Core) act(seen *Install, p *Package, action string, want *State, skipOffline bool, user string) (*Install, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.tx(func(tx *sql.Tx) error {
		inst, err := c.install(tx, seen.ID)
		if err != nil {
			return err
		}
		switch {
		case inst.RemovedAt != nil:
			return Bad("已经卸载了")
		case inst.Last.active():
			return Bad("正在%s，等它做完，或者先停止", ActionTitle(inst.Last.Action))
		case inst.Last.ID != seen.Last.ID:
			return Bad(changedByOthers)
		}
		if err := c.dropCheck(tx, inst); err != nil {
			return err
		}
		return c.start(tx, inst, p, action, want, skipOffline, user)
	}); err != nil {
		return nil, err
	}
	c.changed()
	return c.Install(seen.ID)
}

// Forget 只删平台上的记录，不动机器。机器已经没了，或者安装包没写卸载步骤时用。
func (c *Core) Forget(id string) (*Install, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var inst *Install
	err := c.tx(func(tx *sql.Tx) (err error) {
		if inst, err = c.install(tx, id); err != nil {
			return err
		}
		if inst.Last.active() {
			return Bad("正在%s，先停止", ActionTitle(inst.Last.Action))
		}
		if err := c.dropCheck(tx, inst); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE installs SET removed_at = ? WHERE id = ? AND removed_at IS NULL", now(), id)
		return err
	})
	return inst, err
}

// Rename 改名称。
func (c *Core) Rename(id, name string) error {
	if name = strings.TrimSpace(name); name == "" || len([]rune(name)) > 50 {
		return BadField("name", "名称 1 到 50 个字")
	}
	res, err := c.db.Exec("UPDATE OR IGNORE installs SET name = ? WHERE id = ?", name, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return BadField("name", "已经有叫“%s”的安装，换个名字", name)
	}
	return nil
}

// UsedBy 列出参数取自这个安装的其他安装，正在装、没装完的也算。
func (c *Core) UsedBy(i *Install) ([]Install, error) {
	all, err := c.Installs(i.Env, false)
	return slices.DeleteFunc(all, func(o Install) bool {
		uses := func(m map[string]string) bool { return slices.Contains(slices.Collect(maps.Values(m)), i.ID) }
		return !uses(o.Sources) && (o.Last.Status == RunSuccess || !uses(o.Last.Sources))
	}), err
}

// Changed 列出取自别的安装、而那边后来又变了的参数：包名 → 参数标题。改一次设置就会取到新的。
func (c *Core) Changed(i *Install) (map[string][]string, error) {
	out := map[string][]string{}
	if i.Version == "" || len(i.Sources) == 0 || i.RemovedAt != nil {
		return out, nil
	}
	p, err := getPackage(c.db, i.Package, i.Version)
	if err != nil {
		return out, notMissing(err)
	}
	for pkg, id := range i.Sources {
		src, err := c.Install(id)
		if err != nil {
			return nil, err
		}
		if src.RemovedAt != nil {
			continue
		}
		values, err := c.outputs(src)
		if err != nil {
			if err = notMissing(err); err != nil {
				return nil, err
			}
			continue
		}
		for _, param := range p.Spec.Params {
			if from, name := param.Source(); from == pkg && values[name] != "" && values[name] != i.Params[param.Name] {
				out[pkg] = append(out[pkg], param.Title)
			}
		}
	}
	return out, nil
}

// notMissing 把“没找到”当没事：安装包已经从库里删掉时，靠它算的东西就不显示。
func notMissing(err error) error {
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// resolve 核对要用的机器，把参数补全：先用填的，再用现在的、别的安装给的、默认值，密码可以由平台生成。
func (c *Core) resolve(inst *Install, p *Package, r Request) (*State, error) {
	w := &State{Version: p.Version, Hosts: map[string][]string{}, Params: map[string]string{}, Sources: map[string]string{}}
	for _, role := range p.Spec.Hosts {
		ids, given := r.Hosts[role.Role]
		if !given {
			ids = inst.Hosts[role.Role]
		}
		ids = unique(ids)
		if len(ids) < *role.Min {
			return nil, BadField("hosts."+role.Role, "“%s”至少选 %d 台", role.Title, *role.Min)
		}
		if role.Max > 0 && len(ids) > role.Max {
			return nil, BadField("hosts."+role.Role, "“%s”最多选 %d 台", role.Title, role.Max)
		}
		for _, id := range ids {
			h, err := getHost(c.db, id)
			if err != nil {
				return nil, err
			}
			if h.Env != inst.Env {
				return nil, BadField("hosts."+role.Role, "%s 不在这个环境里", h.Name)
			}
			if arch := p.Spec.Requires.Arch; len(arch) > 0 && !slices.Contains(arch, h.Facts.Arch) {
				return nil, BadField("hosts."+role.Role, "%s 是 %s 的机器，这个安装包只能装在 %s 上", h.Name, h.Facts.Arch, strings.Join(arch, "、"))
			}
		}
		w.Hosts[role.Role] = ids
	}
	outputs := map[string]map[string]string{}
	for i := range p.Spec.Params {
		pkg, _ := p.Spec.Params[i].Source()
		id, given := r.Sources[pkg]
		if !given {
			id = inst.Sources[pkg]
		}
		if pkg == "" || id == "" || w.Sources[pkg] != "" {
			continue
		}
		src, err := c.Install(id)
		if err != nil || src.Package != pkg || src.Env != inst.Env || src.Version == "" || src.RemovedAt != nil {
			if !given {
				continue // 原来取自的安装已经没了，值还在，照旧用
			}
			return nil, BadField("sources."+pkg, "选的 %s 还没装好，或者已经卸载", pkg)
		}
		if outputs[pkg], err = c.outputs(src); err != nil {
			return nil, err
		}
		w.Sources[pkg] = id
	}
	for _, param := range p.Spec.Params {
		value, given := r.Params[param.Name]
		if value == "" && param.Type == pack.TypePassword {
			given = false // 页面上不显示原来的密码，空着就是不改
		}
		pkg, name := param.Source()
		output, linked := outputs[pkg][name]
		old, had := inst.Params[param.Name]
		switch {
		case given && (value != "" || param.Optional):
		case linked && output != "":
			value = output // 每次都取最新的，被依赖的改了端口也跟着变
		case !given && had:
			value = old
		case param.Default != nil:
			value = string(*param.Default)
		case param.Generate:
			value = newPassword()
		case param.Type == pack.TypeBool:
			value = "false"
		}
		field := "params." + param.Name
		if value == "" && param.Required() {
			return nil, BadField(field, "“%s”没填", param.Title)
		}
		if value != "" {
			if err := param.Valid(value); err != nil {
				return nil, BadField(field, "“%s”%s", param.Title, err)
			}
		}
		w.Params[param.Name] = value
	}
	return w, nil
}

// Output 是装好以后的一项结果：访问地址、账号等。
type Output struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Value  string `json:"value"` // 密码不给值，要看另外点
	Secret bool   `json:"secret"`
}

// outputs 算出一个安装的全部输出，密码也在内。
func (c *Core) outputs(i *Install) (map[string]string, error) {
	p, err := getPackage(c.db, i.Package, i.Version)
	if err != nil {
		return nil, err
	}
	hosts, err := c.hostsOf(c.db, i.Hosts)
	if err != nil {
		return nil, err
	}
	env := variables(i, p, i.Hosts, i.Params, hosts)
	maps.Copy(env, i.Vars)
	out := map[string]string{}
	for _, o := range p.Spec.Outputs {
		value, lost := pack.Expand(string(o.Value), env)
		if len(lost) > 0 {
			value = "" // 脚本没写出这个值，当没有
		}
		out[o.Name] = value
	}
	return out, nil
}

// Outputs 列出给人看的输出，密码只说有没有。
func (c *Core) Outputs(i *Install) ([]Output, error) {
	out := []Output{}
	if i.Version == "" {
		return out, nil
	}
	p, err := getPackage(c.db, i.Package, i.Version)
	if err != nil {
		return out, notMissing(err)
	}
	values, err := c.outputs(i)
	if err != nil {
		return nil, err
	}
	for _, o := range p.Spec.Outputs {
		v := Output{o.Name, o.Title, values[o.Name], o.Secret}
		if v.Value == "" {
			continue
		}
		if v.Secret {
			v.Value = ""
		}
		out = append(out, v)
	}
	return out, nil
}

// Secret 取一个密码的明文，输出和参数里的都行。
func (c *Core) Secret(id, name string) (*Install, string, error) {
	i, err := c.Install(id)
	if err != nil {
		return nil, "", err
	}
	if i.Version != "" { // 装好的那次给出的结果在前，上次改到一半时它才是还在用的
		values, err := c.outputs(i)
		if err = notMissing(err); err != nil {
			return nil, "", err
		}
		if v, ok := values[name]; ok {
			return i, v, nil
		}
	}
	if v, ok := i.Current().Params[name]; ok {
		return i, v, nil
	}
	return nil, "", Bad("没有 %s 这一项", name)
}

// hostsOf 取出用到的主机，按编号找。
func (c *Core) hostsOf(q querier, roles map[string][]string) (map[string]*Host, error) {
	out := map[string]*Host{}
	for _, ids := range roles {
		for _, id := range ids {
			if out[id] != nil {
				continue
			}
			h, err := getHost(q, id)
			if err != nil {
				return nil, err
			}
			out[id] = h
		}
	}
	return out, nil
}

// variables 是每一步都一样的变量：参数、版本、各角色的机器地址。
func variables(i *Install, p *Package, roles map[string][]string, params map[string]string, hosts map[string]*Host) map[string]string {
	env := maps.Clone(params)
	if env == nil {
		env = map[string]string{}
	}
	put := func(suffix string, ids []string) {
		var ips, names []string // 顺序一样，写 hosts 文件时一一对得上
		for _, id := range ids {
			ips, names = append(ips, hosts[id].IP), append(names, hosts[id].Name)
		}
		env["HIOPS_HOSTS"+suffix], env["HIOPS_NAMES"+suffix], env["HIOPS_FIRST"+suffix] = strings.Join(ips, " "), strings.Join(names, " "), first(ips)
	}
	var all []string
	for _, role := range p.Spec.Hosts {
		put("_"+pack.RoleVar(role.Role), roles[role.Role])
		all = append(all, roles[role.Role]...)
	}
	put("", unique(all))
	env["HIOPS_INSTALL"], env["HIOPS_PACKAGE"], env["HIOPS_VERSION"] = i.ID, p.Name, p.Version
	return env
}

// unique 去重，保持顺序：顺序决定谁是第一台。
func unique(ids []string) []string {
	out := []string{}
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func first(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func hostLabel(h *Host) string { return fmt.Sprintf("%s（%s）", h.Name, h.IP) }
