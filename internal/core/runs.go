package core

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"hiops/internal/pack"
	"hiops/internal/proto"
)

// 执行的种类。脚本里从 HIOPS_ACTION 能看到。
const (
	ActionInstall   = "install"
	ActionUpgrade   = "upgrade"
	ActionUpdate    = "update" // 版本不变，改参数或机器
	ActionRollback  = "rollback"
	ActionCheck     = "check"
	ActionUninstall = "uninstall"
)

// ActionTitle 是执行种类的中文名。
func ActionTitle(a string) string {
	return map[string]string{ActionInstall: "安装", ActionUpgrade: "升级", ActionUpdate: "改设置", ActionRollback: "回退",
		ActionCheck: "检查", ActionUninstall: "卸载"}[a]
}

// 执行的状态。
const (
	RunRunning  = "running"
	RunStopping = "stopping" // 点了停止，等手上的活停下来
	RunSuccess  = "success"
	RunFailed   = "failed"
	RunStopped  = "stopped"
)

// 一件活的状态。
const (
	TaskWaiting  = "waiting" // 还没轮到这一步
	TaskPending  = "pending" // 等机器来领
	TaskRunning  = "running"
	TaskSuccess  = "success"
	TaskFailed   = "failed"
	TaskCanceled = "canceled"
	TaskSkipped  = "skipped" // 人确认已手工处理，跳过
)

// Run 是一次执行。
type Run struct {
	ID         string              `json:"id"`
	InstallID  string              `json:"installId"`
	Action     string              `json:"action"`
	Version    string              `json:"version"`
	OldVersion string              `json:"oldVersion"`
	Hosts      map[string][]string `json:"-"`
	Removed    []string            `json:"-"` // 这次从安装里去掉的机器
	Params     map[string]string   `json:"-"`
	Sources    map[string]string   `json:"-"`
	Steps      []RunStep           `json:"steps"`
	Status     string              `json:"status"`
	CreatedBy  string              `json:"createdBy"`
	CreatedAt  int64               `json:"createdAt"`
	FinishedAt *int64              `json:"finishedAt"`
	Tasks      []Task              `json:"tasks,omitempty"`
}

func (r *Run) active() bool { return r.Status == RunRunning || r.Status == RunStopping }

// auto 报告是不是平台自动做的检查，这种执行没有发起人。
func (r *Run) auto() bool { return r.Action == ActionCheck && r.CreatedBy == "" }

// RunStep 是执行里的一步，开始时从安装包抄下来。
type RunStep struct {
	Name    string    `json:"name"`
	Kind    string    `json:"kind"`
	On      pack.List `json:"on,omitempty"`
	First   bool      `json:"first,omitempty"`
	Serial  bool      `json:"serial,omitempty"`
	Script  string    `json:"script,omitempty"`
	Target  string    `json:"target,omitempty"`
	Expect  string    `json:"expect,omitempty"`
	Wait    int       `json:"wait,omitempty"` // 没过就再试，最多试这么多秒
	Timeout int       `json:"timeout"`
}

// Task 是一步在一台机器上的活。
type Task struct {
	ID         int64  `json:"id"`
	Step       int    `json:"step"`
	HostID     string `json:"hostId"`
	HostName   string `json:"hostName"`
	HostIP     string `json:"hostIp"`
	Online     bool   `json:"online"`
	Role       string `json:"role"`
	Status     string `json:"status"`
	Attempt    int    `json:"attempt"`
	Error      string `json:"error"`
	Busy       string `json:"busy,omitempty"` // 等机器来领时，它正在忙哪个安装的事
	StartedAt  *int64 `json:"startedAt"`
	FinishedAt *int64 `json:"finishedAt"`
}

func (t Task) done() bool   { return t.Status == TaskSuccess || t.Status == TaskSkipped }
func (t Task) active() bool { return t.Status == TaskPending || t.Status == TaskRunning }

const runColumns = "id, install_id, action, version, old_version, hosts, removed, params, sources, steps, status, created_by, created_at, finished_at"

func (c *Core) scanRun(scan func(...any) error, r *Run) error {
	var params []byte
	if err := scan(&r.ID, &r.InstallID, &r.Action, &r.Version, &r.OldVersion, jsonCol{&r.Hosts}, jsonCol{&r.Removed}, &params, jsonCol{&r.Sources},
		jsonCol{&r.Steps}, &r.Status, &r.CreatedBy, &r.CreatedAt, &r.FinishedAt); err != nil {
		return err
	}
	return c.unseal(params, &r.Params)
}

// lastChange 是查询里“这个安装最近一次改动”的编号，检查不算改动。
const lastChange = "(SELECT id FROM runs WHERE install_id = i.id AND action <> 'check' ORDER BY created_at DESC, rowid DESC LIMIT 1)"

// recent 补上安装最近的改动和检查。
func (c *Core) recent(q querier, i *Install) error {
	latest := func(where string, args ...any) (*Run, error) {
		var r Run
		err := c.scanRun(q.QueryRow("SELECT "+runColumns+" FROM runs WHERE install_id = ? AND "+where+" ORDER BY created_at DESC, rowid DESC LIMIT 1", append([]any{i.ID}, args...)...).Scan, &r)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return &r, err
	}
	var err error
	if i.Last, err = latest("action <> 'check'"); err != nil {
		return err
	}
	if i.Check, err = latest("action = 'check' AND status IN ('success', 'failed') AND created_at >= ?", i.Last.CreatedAt); err != nil {
		return err
	}
	i.Doing, err = latest("action = 'check' AND status IN ('running', 'stopping')")
	return err
}

// Runs 列出一个安装的全部执行，新的在前。平台自动做的检查只留最近做完的一次。
func (c *Core) Runs(install string) ([]Run, error) {
	return list(c.db, c.scanRun, "SELECT "+runColumns+` FROM runs WHERE install_id = ? AND (action <> 'check' OR created_by <> '' OR status IN ('success', 'failed'))
		ORDER BY created_at DESC, rowid DESC`, install)
}

// Run 取一次执行，连同每台机器上的活。
func (c *Core) Run(id string) (*Run, error) {
	r, err := c.run(c.db, id)
	if err != nil {
		return nil, err
	}
	r.Tasks, err = tasksOf(c.db, id)
	return r, err
}

func (c *Core) run(q querier, id string) (*Run, error) {
	var r Run
	err := c.scanRun(q.QueryRow("SELECT "+runColumns+" FROM runs WHERE id = ?", id).Scan, &r)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing("执行")
	}
	return &r, err
}

func tasksOf(q querier, run string) ([]Task, error) {
	return list(q, func(scan func(...any) error, t *Task) error {
		var seen int64
		err := scan(&t.ID, &t.Step, &t.HostID, &t.HostName, &t.HostIP, &seen, &t.Role, &t.Status, &t.Attempt, &t.Error, &t.Busy, &t.StartedAt, &t.FinishedAt)
		t.Online = now()-seen < onlineFor.Milliseconds()
		return err
	}, `SELECT t.id, step, host_id, h.name, h.ip, h.last_seen, role, status, attempt, error,
		CASE WHEN status = 'pending' THEN coalesce((SELECT i.name FROM tasks o JOIN runs r ON r.id = o.run_id JOIN installs i ON i.id = r.install_id
			WHERE o.host_id = t.host_id AND o.status = 'running' AND o.run_id <> t.run_id LIMIT 1), '') ELSE '' END, started_at, finished_at
		FROM tasks t JOIN hosts h ON h.id = t.host_id WHERE run_id = ? ORDER BY t.id`, run)
}

// planned 是一步和它要在哪些机器上做。
type planned struct {
	RunStep
	hosts map[string][]string
}

// 安装时服务起来要时间，检查等到超时为止。单独检查时服务应该已经好了：没过只再试几秒，排除一时的抖动；
// 一步也不许做太久，免得占着机器。
const (
	checkWait    = 5
	checkTimeout = 60
)

// plan 按执行种类挑出安装包里的步骤，前后加上平台自己的步骤。
// removed 是从安装里去掉的机器，等其他机器都改好了再按卸载步骤清理它们。
func plan(s *pack.Spec, action string, hosts, removed map[string][]string) []planned {
	steps := func(steps []pack.Step, hosts map[string][]string, check bool) []planned {
		var out []planned
		for _, st := range steps {
			p := planned{RunStep{Name: st.Name, Kind: proto.Run, On: st.On, First: st.First, Serial: st.Serial, Script: st.Run, Expect: st.Expect, Timeout: int(st.Timeout)}, hosts}
			switch {
			case st.HTTP != "":
				p.Kind, p.Target = proto.HTTP, st.HTTP
			case st.TCP != "":
				p.Kind, p.Target = proto.TCP, st.TCP
			}
			switch {
			case action == ActionCheck:
				p.Wait, p.Timeout = checkWait, min(p.Timeout, checkTimeout)
			case check || p.Kind != proto.Run:
				p.Wait = p.Timeout
			}
			out = append(out, p)
		}
		return out
	}
	clean := func(hosts map[string][]string) []planned {
		return append(steps(s.Uninstall, hosts, false), planned{RunStep: RunStep{Name: "清理下发的文件", Kind: proto.Clean, Timeout: 600}, hosts: hosts})
	}
	switch action {
	case ActionCheck:
		return steps(s.Check, hosts, true)
	case ActionUninstall:
		return clean(hosts)
	}
	do := s.Install
	if len(s.Upgrade) > 0 && (action == ActionUpgrade || action == ActionRollback) {
		do = s.Upgrade
	}
	out := []planned{{RunStep: RunStep{Name: "检查机器，下发文件", Kind: proto.Prepare, Timeout: 6 * 3600}, hosts: hosts}}
	out = append(append(out, steps(do, hosts, false)...), steps(s.Check, hosts, true)...)
	if len(removed) > 0 {
		for _, st := range clean(removed) {
			st.Name += "（去掉的机器）"
			out = append(out, st)
		}
	}
	return out
}

// place 是一台机器和它在这一步里算哪个角色。
type place struct{ host, role string }

// targets 选出一步要在哪些机器上做，一台机器有几个角色也只做一次。
func targets(s *pack.Spec, hosts map[string][]string, on pack.List, first bool) []place {
	if len(on) == 0 {
		for _, r := range s.Hosts {
			on = append(on, r.Role)
		}
	}
	var out []place
	for _, role := range on {
		for _, id := range hosts[role] {
			if !slices.ContainsFunc(out, func(p place) bool { return p.host == id }) {
				out = append(out, place{id, role})
			}
		}
	}
	if first && len(out) > 1 {
		out = out[:1]
	}
	return out
}

// start 建一次执行，把每一步在每台机器上的活都列好，然后放出第一步。
// 有机器离线就不开始；skipOffline 时不管离线的那些，只给卸载用。
func (c *Core) start(tx *sql.Tx, inst *Install, p *Package, action string, want *State, skipOffline bool, user string) error {
	hosts, err := c.hostsOf(tx, want.Hosts)
	if err != nil {
		return err
	}
	var offline []string
	for _, h := range hosts {
		if !h.Online {
			offline = append(offline, hostLabel(h))
		}
	}
	slices.Sort(offline)
	switch {
	case len(offline) > 0 && !skipOffline:
		return Bad("%s 离线，先让它恢复连接", strings.Join(offline, "、"))
	case len(offline) > 0 && len(offline) == len(hosts):
		return Bad("机器全部离线，没法卸载。机器已经不在了的话，用“只删记录”")
	}
	on, err := c.onlineOnly(tx, want.Hosts)
	if err != nil {
		return err
	}
	// 以前装过、或者上次没做完时用到，这次不要了的机器，也按卸载步骤清理。离线的清理不了，只把地址告诉脚本。
	gone, removed := left(inst, want.Hosts, action), []string{}
	for _, ids := range gone {
		removed = append(removed, ids...)
	}
	if gone, err = c.onlineOnly(tx, gone); err != nil {
		return err
	}
	if action == ActionUninstall {
		for role, ids := range gone {
			on[role] = append(on[role], ids...)
		}
	}
	steps := plan(p.Spec, action, on, gone)
	r := Run{ID: NewID(), Steps: make([]RunStep, len(steps))}
	for i, st := range steps {
		r.Steps[i] = st.RunStep
	}
	if _, err := tx.Exec("INSERT INTO runs("+runColumns+") VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,NULL)",
		r.ID, inst.ID, action, p.Version, want.Old, toJSON(want.Hosts), toJSON(unique(removed)), c.seal(want.Params), toJSON(want.Sources),
		toJSON(r.Steps), RunRunning, user, now()); err != nil {
		return err
	}
	for i, st := range steps {
		for _, t := range targets(p.Spec, st.hosts, st.On, st.First) {
			if _, err := tx.Exec("INSERT INTO tasks(run_id, step, host_id, role, status) VALUES(?,?,?,?,?)", r.ID, i, t.host, t.role, TaskWaiting); err != nil {
				return err
			}
		}
	}
	return c.advance(tx, r.ID)
}

// left 找出原来在用、这次不再用的机器。
func left(inst *Install, want map[string][]string, action string) map[string][]string {
	out := map[string][]string{}
	if inst.Last == nil || action == ActionCheck {
		return out
	}
	before := []map[string][]string{inst.Hosts}
	if inst.Last.Status != RunSuccess {
		before = append(before, inst.Last.Hosts)
	}
	keep := map[string]bool{}
	for _, ids := range want {
		for _, id := range ids {
			keep[id] = true
		}
	}
	for _, roles := range before {
		for role, ids := range roles {
			for _, id := range ids {
				if !keep[id] && !slices.Contains(out[role], id) {
					out[role] = append(out[role], id)
				}
			}
		}
	}
	return out
}

func (c *Core) onlineOnly(q querier, roles map[string][]string) (map[string][]string, error) {
	hosts, err := c.hostsOf(q, roles)
	out := map[string][]string{}
	for role, ids := range roles {
		for _, id := range ids {
			if hosts[id] != nil && hosts[id].Online {
				out[role] = append(out[role], id)
			}
		}
	}
	return out, err
}

// advance 看现在的状态，决定下一步。任何一件活有了结果都调一次。
func (c *Core) advance(tx *sql.Tx, runID string) error {
	r, err := c.run(tx, runID)
	if err != nil || !r.active() {
		return err
	}
	tasks, err := tasksOf(tx, runID)
	if err != nil {
		return err
	}
	set := func(t Task, status string) error {
		_, err := tx.Exec("UPDATE tasks SET status = ? WHERE id = ?", status, t.ID)
		return err
	}
	if r.Status == RunStopping {
		running := false
		for _, t := range tasks {
			switch t.Status {
			case TaskRunning:
				running = true
			case TaskWaiting, TaskPending:
				if err := set(t, TaskCanceled); err != nil {
					return err
				}
			}
		}
		if running {
			return nil
		}
		return c.finish(tx, r, RunStopped)
	}
	if r.Action == ActionCheck { // 检查每一步都做，一次看全哪些不好；改动做错一步就停
		doing, failed := false, false
		for _, t := range tasks {
			if t.Status == TaskWaiting {
				if err := set(t, TaskPending); err != nil {
					return err
				}
			}
			doing = doing || t.active() || t.Status == TaskWaiting
			failed = failed || t.Status == TaskFailed
		}
		switch {
		case doing:
			return nil
		case failed:
			return c.finish(tx, r, RunFailed)
		}
		return c.finish(tx, r, RunSuccess)
	}
	for i := range r.Steps {
		var waiting []Task
		failed, active := false, false
		for _, t := range tasks {
			if t.Step != i || t.done() {
				continue
			}
			switch {
			case t.active():
				active = true
			case t.Status == TaskWaiting:
				waiting = append(waiting, t)
			default:
				failed = true
			}
		}
		switch {
		case failed && active:
			return nil // 等同一步里其他机器做完，再一起报
		case failed:
			return c.finish(tx, r, RunFailed)
		case r.Steps[i].Serial && active:
			return nil
		case r.Steps[i].Serial && len(waiting) > 0:
			return set(waiting[0], TaskPending)
		case len(waiting) > 0:
			for _, t := range waiting {
				if err := set(t, TaskPending); err != nil {
					return err
				}
			}
			return nil
		case active:
			return nil
		}
	}
	return c.finish(tx, r, RunSuccess)
}

// finish 结束一次执行。成功了才把安装改成新的样子，失败的话记录还是原来的版本和参数。
func (c *Core) finish(tx *sql.Tx, r *Run, status string) error {
	inst, err := c.install(tx, r.InstallID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE runs SET status = ?, finished_at = ? WHERE id = ?", status, now(), r.ID); err != nil {
		return err
	}
	switch {
	case r.Action == ActionCheck:
		return c.checked(tx, inst, r, status)
	case status != RunSuccess:
		return nil
	case r.Action == ActionUninstall:
		_, err = tx.Exec("UPDATE installs SET removed_at = ?, updated_at = ? WHERE id = ?", now(), now(), inst.ID)
		return err
	}
	vars, err := c.vars(tx, inst, r.ID)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE installs SET version = ?, hosts = ?, params = ?, sources = ?, vars = ?, updated_at = ? WHERE id = ?",
		r.Version, toJSON(r.Hosts), c.seal(r.Params), toJSON(r.Sources), c.seal(vars), now(), inst.ID)
	return err
}

// checked 在一次检查做完时，把服务坏了、好了记进操作记录。自动检查隔一会儿就有一次，只留最近的。
func (c *Core) checked(tx *sql.Tx, inst *Install, r *Run, status string) error {
	wasOK := inst.Check == nil || inst.Check.Status == RunSuccess
	switch {
	case status == RunStopped:
		return nil
	case status == RunFailed && wasOK:
		var reason string
		if err := tx.QueryRow("SELECT error FROM tasks WHERE run_id = ? AND status = ? ORDER BY id LIMIT 1", r.ID, TaskFailed).Scan(&reason); err != nil {
			return err
		}
		record(tx, Platform, "检查没过", inst.Name, reason)
	case status == RunSuccess && !wasOK:
		record(tx, Platform, "检查恢复正常", inst.Name, "")
	}
	old, err := list(tx, func(scan func(...any) error, id *string) error { return scan(id) },
		"SELECT id FROM runs WHERE install_id = ? AND action = 'check' AND created_by = '' AND id <> ?", inst.ID, r.ID)
	if err != nil {
		return err
	}
	for _, id := range old {
		if _, err := tx.Exec("DELETE FROM tasks WHERE run_id = ?", id); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM runs WHERE id = ?", id); err != nil {
			return err
		}
		os.RemoveAll(filepath.Join(c.Dir, "logs", id))
	}
	return nil
}

// dropCheck 停掉正在做的检查，给改动或新的检查让路。
func (c *Core) dropCheck(tx *sql.Tx, inst *Install) error {
	if inst.Doing == nil {
		return nil
	}
	if _, err := tx.Exec("UPDATE tasks SET status = ?, finished_at = ? WHERE run_id = ? AND status IN (?, ?, ?)", TaskCanceled, now(), inst.Doing.ID,
		TaskWaiting, TaskPending, TaskRunning); err != nil {
		return err
	}
	_, err := tx.Exec("UPDATE runs SET status = ?, finished_at = ? WHERE id = ?", RunStopped, now(), inst.Doing.ID)
	return err
}

// Patrol 把装好的服务检查一遍，查过不到 every 的不查。没写检查的、有机器离线的查不了，跳过。
func (c *Core) Patrol(every time.Duration) error {
	envs, err := c.Envs()
	if err != nil {
		return err
	}
	for _, e := range envs {
		all, err := c.Installs(e.ID, false)
		if err != nil {
			return err
		}
		for i := range all {
			inst := &all[i]
			at := inst.Last.FinishedAt
			if inst.Check != nil {
				at = inst.Check.FinishedAt
			}
			if inst.Doing != nil {
				at = &inst.Doing.CreatedAt // 上一次还没查完，多半是机器中途离线了，过了时间重新来
			}
			if s := inst.Status(); s != StatusOK && s != StatusUnhealthy || now()-*at < every.Milliseconds() {
				continue
			}
			var bad *Error
			if _, err := c.Check(inst.ID, ""); err != nil && !errors.As(err, &bad) {
				return err
			}
		}
	}
	return nil
}

// vars 是脚本写出来的值：以前装的时候写的，加上这次已经做完的步骤写的。
func (c *Core) vars(q querier, inst *Install, runID string) (map[string]string, error) {
	out := maps.Clone(inst.Vars)
	if out == nil {
		out = map[string]string{}
	}
	all, err := list(q, func(scan func(...any) error, m *map[string]string) error {
		var data []byte
		if err := scan(&data); err != nil {
			return err
		}
		return c.unseal(data, m)
	}, "SELECT outputs FROM tasks WHERE run_id = ? AND status = ? AND outputs IS NOT NULL ORDER BY id", runID, TaskSuccess)
	for _, m := range all {
		maps.Copy(out, m)
	}
	return out, err
}

// Claim 给来问活的机器派活。known 是它手上正在做的：没在做的补发，已经取消的让它停。
// 一台机器同一时间只做一件，人点的先做，平台自动做的检查往后排。
func (c *Core) Claim(host *Host, known []int64) (*proto.Task, []int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var cancel []int64
	for _, id := range known {
		var status string
		err := c.db.QueryRow(`SELECT CASE WHEN r.status = 'stopping' THEN 'stopping' ELSE t.status END FROM tasks t JOIN runs r ON r.id = t.run_id
			WHERE t.id = ? AND host_id = ?`, id, host.ID).Scan(&status)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, err
		}
		if status != TaskRunning {
			cancel = append(cancel, id)
		}
	}
	if len(known) > 0 {
		return nil, cancel, nil
	}
	for {
		var id int64
		var runID string
		err := c.db.QueryRow(`SELECT t.id, run_id FROM tasks t JOIN runs r ON r.id = t.run_id WHERE host_id = ? AND t.status IN (?, ?)
			ORDER BY t.status = ? DESC, r.action = 'check' AND r.created_by = '', t.id LIMIT 1`, host.ID, TaskRunning, TaskPending, TaskRunning).Scan(&id, &runID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, err
		}
		var task *proto.Task
		err = c.tx(func(tx *sql.Tx) error {
			if _, err := tx.Exec("UPDATE tasks SET status = ?, started_at = coalesce(started_at, ?) WHERE id = ?", TaskRunning, now(), id); err != nil {
				return err
			}
			var err error
			task, err = c.task(tx, runID, id, host)
			var bad *Error
			if errors.As(err, &bad) { // 派不出去，多半是地址里用了没有的变量。算它失败，再看别的
				if _, err := tx.Exec("UPDATE tasks SET status = ?, error = ?, finished_at = ? WHERE id = ?", TaskFailed, bad.Text, now(), id); err != nil {
					return err
				}
				return c.advance(tx, runID)
			}
			return err
		})
		if task != nil || err != nil {
			return task, nil, err
		}
	}
}

// task 写出一件活要的全部内容。
func (c *Core) task(q querier, runID string, id int64, host *Host) (*proto.Task, error) {
	r, err := c.run(q, runID)
	if err != nil {
		return nil, err
	}
	inst, err := c.install(q, r.InstallID)
	if err != nil {
		return nil, err
	}
	p, err := getPackage(q, inst.Package, r.Version)
	if err != nil {
		return nil, err
	}
	hosts, err := c.hostsOf(q, r.Hosts)
	if err != nil {
		return nil, err
	}
	var step int
	t := &proto.Task{ID: id, Install: inst.ID, Digest: p.Digest, Files: p.Files}
	var role string
	if err := q.QueryRow("SELECT step, role, attempt FROM tasks WHERE id = ?", id).Scan(&step, &role, &t.Attempt); err != nil {
		return nil, err
	}
	st := r.Steps[step]
	t.Kind, t.Script, t.Target, t.Expect, t.Wait, t.Timeout = st.Kind, st.Script, st.Target, st.Expect, st.Wait, st.Timeout

	t.Env = variables(inst, p, r.Hosts, r.Params, hosts)
	vars, err := c.vars(q, inst, r.ID)
	if err != nil {
		return nil, err
	}
	maps.Copy(t.Env, vars)
	gone, err := c.hostsOf(q, map[string][]string{"": r.Removed})
	if err != nil {
		return nil, err
	}
	var ips []string
	for _, id := range r.Removed {
		ips = append(ips, gone[id].IP)
	}
	maps.Copy(t.Env, map[string]string{
		"HIOPS_REMOVED": strings.Join(ips, " "),
		"HIOPS_ACTION":  r.Action, "HIOPS_OLD_VERSION": r.OldVersion, "HIOPS_ROLE": role,
		"HIOPS_INDEX": strconv.Itoa(slices.Index(r.Hosts[role], host.ID)),
		"HIOPS_IP":    host.IP, "HIOPS_HOSTNAME": host.Name, "HIOPS_ARCH": host.Facts.Arch,
	})
	var mine map[string]bool
	if t.Kind == proto.Prepare {
		if mine, err = c.portsOf(q, inst.ID, host.ID, p.Spec); err != nil {
			return nil, err
		}
	}
	for _, param := range p.Spec.Params {
		value := r.Params[param.Name]
		if param.Type == pack.TypePassword && len(value) >= 4 {
			t.Secrets = append(t.Secrets, value)
		}
		if port, err := strconv.Atoi(value); err == nil && t.Kind == proto.Prepare && !mine[value] && opens(r, param, host.ID) {
			t.Ports = append(t.Ports, proto.Port{Title: param.Title, Port: port})
		}
	}
	for _, o := range p.Spec.Outputs { // 脚本写出来的值，标了保密的也要在日志里遮住
		for _, name := range pack.Refs(string(o.Value)) {
			if v := vars[name]; o.Secret && len(v) >= 4 {
				t.Secrets = append(t.Secrets, v)
			}
		}
	}
	for _, text := range []*string{&t.Target, &t.Expect} {
		var lost []string
		if *text, lost = pack.Expand(*text, t.Env); len(lost) > 0 {
			return nil, Bad("“%s”里的变量 %s 没有值", st.Name, strings.Join(lost, "、"))
		}
	}
	return t, nil
}

// portsOf 是这套安装在一台机器上用过的端口：以前查过，现在占着它的就是这套安装自己，不用再查。
func (c *Core) portsOf(q querier, install, host string, s *pack.Spec) (map[string]bool, error) {
	before, err := list(q, c.scanRun, "SELECT "+runColumns+` FROM runs WHERE install_id = ? AND action NOT IN ('check', 'uninstall')
		AND id IN (SELECT run_id FROM tasks WHERE host_id = ? AND step = 0 AND status IN ('success', 'skipped'))`, install, host)
	out := map[string]bool{}
	for _, r := range before {
		for _, param := range s.Params {
			if opens(&r, param, host) {
				out[r.Params[param.Name]] = true
			}
		}
	}
	return out, err
}

// opens 报告 param 是不是这套安装自己要在 host 上开的端口。取自别的安装的是别人的端口，那边开着才对。
func opens(r *Run, param pack.Param, host string) bool {
	if param.Type != pack.TypePort || param.From != "" {
		return false
	}
	for role, ids := range r.Hosts {
		if (len(param.On) == 0 || slices.Contains(param.On, role)) && slices.Contains(ids, host) {
			return true
		}
	}
	return false
}

var outputName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// Finish 收一件活的结果，推进执行。
func (c *Core) Finish(host *Host, id int64, res proto.Result) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(res.Outputs, func(k, _ string) bool { return !outputName.MatchString(k) || strings.HasPrefix(k, "HIOPS_") })
	err := c.tx(func(tx *sql.Tx) error {
		var runID, status, action string
		err := tx.QueryRow("SELECT run_id, r.status, r.action FROM tasks t JOIN runs r ON r.id = t.run_id WHERE t.id = ? AND host_id = ? AND t.status = ?",
			id, host.ID, TaskRunning).Scan(&runID, &status, &action)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // 已经收过，或者早就不等它了
		}
		if err != nil {
			return err
		}
		if res.Lost && action == ActionCheck && status == RunRunning { // 检查做几遍都一样，断了就再做，不能当成服务坏了
			_, err := tx.Exec("UPDATE tasks SET status = ?, started_at = NULL WHERE id = ?", TaskPending, id)
			return err
		}
		result := TaskSuccess
		switch {
		case res.Error != "" && status == RunStopping:
			result = TaskCanceled
		case res.Error != "":
			result = TaskFailed
		}
		if _, err := tx.Exec("UPDATE tasks SET status = ?, error = ?, outputs = ?, finished_at = ? WHERE id = ?",
			result, cut(res.Error, 2000), c.seal(res.Outputs), now(), id); err != nil {
			return err
		}
		return c.advance(tx, runID)
	})
	c.changed()
	return err
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// control 改一次执行，只对这个安装最近的那次改动、正在做的检查有效。
func (c *Core) control(id string, change func(*sql.Tx, *Run) error) (*Install, *Run, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var inst *Install
	var r *Run
	err := c.tx(func(tx *sql.Tx) error {
		var err error
		if r, err = c.run(tx, id); err != nil {
			return err
		}
		if inst, err = c.install(tx, r.InstallID); err != nil {
			return err
		}
		if inst.RemovedAt != nil || id != inst.Last.ID && (inst.Doing == nil || id != inst.Doing.ID) {
			return Bad("这次执行已经过去了，刷新页面看最新的")
		}
		if err := change(tx, r); err != nil {
			return err
		}
		return c.advance(tx, id)
	})
	c.changed()
	return inst, r, err
}

// Retry 从停下的地方接着做：没成功的重做，成功的不动。安装包重新上传过的，没做的步骤用新的内容。
func (c *Core) Retry(id string) (*Install, *Run, error) {
	return c.resume(id, func(tx *sql.Tx) error {
		r, err := c.run(tx, id)
		if err != nil {
			return err
		}
		inst, err := c.install(tx, r.InstallID)
		if err != nil {
			return err
		}
		p, err := getPackage(tx, inst.Package, r.Version)
		if err != nil {
			return err
		}
		for _, removed := range []map[string][]string{nil, {"": nil}} { // 有没有去掉机器，步骤不一样多
			steps := plan(p.Spec, r.Action, nil, removed)
			if !slices.EqualFunc(steps, r.Steps, func(a planned, b RunStep) bool {
				return a.Name == b.Name && a.Kind == b.Kind && slices.Equal(a.On, b.On) && a.First == b.First
			}) {
				continue
			}
			for i, st := range steps {
				r.Steps[i] = st.RunStep
			}
			_, err := tx.Exec("UPDATE runs SET steps = ? WHERE id = ?", toJSON(r.Steps), id)
			return err
		}
		if r.Action == ActionUninstall {
			return Bad("安装包的步骤改过，和上次接不上了。重新点一次“卸载”")
		}
		return Bad("安装包的步骤改过，和上次接不上了。点“从头再做”")
	})
}

// Skip 把失败的活当成已经处理好，接着做后面的。
func (c *Core) Skip(id string) (*Install, *Run, error) {
	return c.resume(id, func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE tasks SET status = ? WHERE run_id = ? AND status = ?", TaskSkipped, id, TaskFailed)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return Bad("没有失败的步骤可以跳过")
		}
		return nil
	})
}

func (c *Core) resume(id string, before func(*sql.Tx) error) (*Install, *Run, error) {
	return c.control(id, func(tx *sql.Tx, r *Run) error {
		if r.Status != RunFailed && r.Status != RunStopped {
			return Bad("只有失败或停止的执行能接着做")
		}
		if err := before(tx); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE tasks SET status = ?, attempt = attempt + (started_at IS NOT NULL), error = '', outputs = NULL, started_at = NULL, finished_at = NULL
			WHERE run_id = ? AND status IN (?, ?)`, TaskWaiting, id, TaskFailed, TaskCanceled); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE runs SET status = ?, finished_at = NULL WHERE id = ?", RunRunning, id)
		return err
	})
}

// Stop 停止执行。正在跑的脚本会被结束；再点一次就不等离线的机器了。
func (c *Core) Stop(id string) (*Install, *Run, error) {
	return c.control(id, func(tx *sql.Tx, r *Run) error {
		if !r.active() {
			return Bad("已经结束了")
		}
		if r.Status == RunStopping {
			_, err := tx.Exec("UPDATE tasks SET status = ?, error = '没等到机器回话就停了', finished_at = ? WHERE run_id = ? AND status = ?", TaskCanceled, now(), id, TaskRunning)
			return err
		}
		_, err := tx.Exec("UPDATE runs SET status = ? WHERE id = ?", RunStopping, id)
		return err
	})
}

func (c *Core) logFile(run string, task int64, attempt int) string {
	return filepath.Join(c.Dir, "logs", run, fmt.Sprintf("%d-%d.log", task, attempt))
}

// AppendLog 接着写日志，返回现在的长度。at 不等于现在的长度时不写，节点程序按返回的长度重发。
func (c *Core) AppendLog(host *Host, task int64, attempt int, at int64, data []byte) (int64, error) {
	var run string
	err := c.db.QueryRow("SELECT run_id FROM tasks WHERE id = ? AND host_id = ?", task, host.ID).Scan(&run)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, missing("活")
	}
	if err != nil {
		return 0, err
	}
	file := c.logFile(run, task, attempt)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil || size != at {
		return size, err
	}
	n, err := f.Write(data)
	return size + int64(n), err
}

// Log 是一段日志。
type Log struct {
	Text string `json:"text"`
	Next int64  `json:"next"` // 下次从这里接着读
	Size int64  `json:"size"`
}

const logChunk = 256 << 10

// OpenLog 打开一件活的日志，还没有时返回 nil。attempt 为 0 打开最近一次的。
func (c *Core) OpenLog(task int64, attempt int) (*os.File, error) {
	var run string
	var latest int
	err := c.db.QueryRow("SELECT run_id, attempt FROM tasks WHERE id = ?", task).Scan(&run, &latest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing("日志")
	}
	if err != nil {
		return nil, err
	}
	if attempt == 0 {
		attempt = latest
	}
	f, err := os.Open(c.logFile(run, task, attempt))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return f, err
}

// ReadLog 从 from 开始读一段；from 是负数时读最后那么多。
func (c *Core) ReadLog(task int64, attempt int, from int64) (*Log, error) {
	f, err := c.OpenLog(task, attempt)
	if err != nil {
		return nil, err
	}
	if f == nil {
		return &Log{}, nil
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	cutHead := false
	if from < 0 {
		from = max(size+from, 0)
		cutHead = from > 0
	}
	buf := make([]byte, min(max(size-from, 0), logChunk))
	n, err := f.ReadAt(buf, from)
	if err != nil && err != io.EOF {
		return nil, err
	}
	buf = buf[:n]
	// 只给整行，免得把一个汉字切成两半；写完的日志最后没有换行也给。
	if i := strings.LastIndexByte(string(buf), '\n'); i >= 0 && from+int64(n) < size {
		buf = buf[:i+1]
	}
	out := &Log{Next: from + int64(len(buf)), Size: size}
	text := string(buf)
	if cutHead {
		_, text, _ = strings.Cut(text, "\n")
	}
	out.Text = strings.ToValidUTF8(text, "�")
	return out, nil
}
