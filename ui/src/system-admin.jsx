import React, { useEffect, useRef, useState } from "react";
import {
  Blocks,
  LayoutList,
  Layers,
  Network,
  BookOpen,
  CalendarClock,
  HardDrive,
  History,
  Plus,
  Settings,
  Server,
  ShieldCheck,
  SlidersHorizontal,
  UserRound,
  UsersRound,
} from "lucide-react";
import { Directory } from "./identity";
import Grants from "./grants";
import { AccessPolicies } from "./access-policies";
import { accountHome, componentTemplatesHash, environmentHome, environmentSettingsHash, hostSoftwareHash, integrationsHash, permissionsHash, permissionsLink, portalHome, saltMinionHash, saltMinionLink, schedulesHash, schedulesLink, specHistoryHash, systemHome } from "./entry-path";
import { api, Field, Modal } from "./shared";
import { RegistryEditor } from "./system-registry";
import { DeliveryFiles } from "./delivery-files";
import { HostSoftware } from "./host-software";
import { Schedules } from "./system-schedules";
import { SaltMinions } from "./salt-minions";
import { ComponentTemplatesWorkbench, SpecHistoryWorkbench } from "./v535-workbench";
import { SystemIntegrationsWorkbench } from "./system-integrations";
import "./system-admin.css";

const schedulingSection = { title: "定时任务", hash: schedulesHash, icon: CalendarClock };
const saltSection = { title: "Salt Minion 归属", hash: saltMinionHash, icon: Network };
const componentTemplatesSection = { title: "组件与模型版本", hash: componentTemplatesHash, icon: Blocks };
const specHistorySection = { title: "部署规格历史", hash: specHistoryHash, icon: Layers };
const integrationsSection = { title: "集成与存储配置", hash: integrationsHash, icon: HardDrive };
const sections = {
  environments: { title: "环境设置", hash: environmentSettingsHash, icon: SlidersHorizontal },
  hostSoftware: { title: "主机软件", hash: hostSoftwareHash, icon: Server },
  permissions: { title: "环境权限", hash: permissionsHash, icon: ShieldCheck },
  users: { title: "用户管理", hash: "#/admin/user", icon: UsersRound },
};
const environmentTypes = {
  development: "开发环境",
  staging: "预发布环境",
  production: "生产环境",
  custom: "自定义环境",
};
const roles = { viewer: "只读成员", operator: "环境操作员", admin: "环境管理员" };
const accountStates = { active: "已启用", pending: "待设密码", disabled: "已停用" };
const environmentsPath = "/system/environments";
const environmentPath = id => environmentsPath + "/" + encodeURIComponent(id);

function useSystemEnvironments(includeMembers = false) {
  const [catalog, setCatalog] = useState({ loading: true, environments: [], error: "" });
  useEffect(() => {
    const request = new AbortController();
    const settings = api(environmentsPath, { signal: request.signal });
    const memberships = includeMembers ? api("/environments", { signal: request.signal }) : Promise.resolve([]);
    Promise.all([settings, memberships])
      .then(([managed, joined]) => {
        const permitted = new Map(joined.map(item => [item.id, item]));
        for (const item of managed) permitted.set(item.id, item);
        const environments = Array.from(permitted.values()).sort((a, b) => a.name.localeCompare(b.name, "zh-CN"));
        setCatalog({ loading: false, environments, error: "" });
      })
      .catch(error => {
        if (error.name !== "AbortError") setCatalog({ loading: false, environments: [], error: error.message });
      });
    return () => request.abort();
  }, [includeMembers]);
  return [catalog, setCatalog];
}

function Options({ values }) {
  return Object.entries(values).map(([value, label]) => <option key={value} value={value}>{label}</option>);
}

function ErrorMessage({ message }) {
  return message ? <p role="alert" className="sys-admin-error">{message}</p> : null;
}

function EmptyRow({ columns, children }) {
  return <tr><td colSpan={columns} className="sys-admin-empty">{children}</td></tr>;
}

function DialogActions({ close, busy, label }) {
  return <footer>
    <button type="button" className="sys-admin-button" disabled={busy} onClick={close}>取消</button>
    <button className="sys-admin-button is-primary" disabled={busy}>{label}</button>
  </footer>;
}

function EnvironmentEditor({ environment, close, saved }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function submit(event) {
    event.preventDefault();
    const values = new FormData(event.currentTarget);
    const body = {
      name: values.get("name").trim(),
      class: values.get("class"),
      description: values.get("description").trim(),
      localDeploymentParameters: values.get("parameterStore") === "environment",
      protected: values.get("protected") === "on",
      maintenanceReadOnly: values.get("maintenanceReadOnly") === "on",
      changeApprovalRequired: values.get("changeApprovalRequired") === "on",
    };
    setBusy(true);
    setError("");
    try {
      if (environment) body.revision = environment.revision;
      const result = await api(environment ? environmentPath(environment.id) : environmentsPath, {
        method: environment ? "PATCH" : "POST",
        body,
      });
      saved(result);
    } catch (failure) {
      setError(failure.message);
      setBusy(false);
    }
  }

  return <Modal className="sys-admin-modal" title={environment ? "编辑环境" : "新建环境"} close={() => { if (!busy) close(); }}>
    <form className="sys-admin-form" onSubmit={submit}>
      <Field label="环境名称"><input name="name" defaultValue={environment?.name} maxLength={150} required autoFocus /></Field>
      <Field label="环境类型">
        <select name="class" defaultValue={environment?.class || "custom"}>
          <Options values={environmentTypes} />
        </select>
      </Field>
      <Field label="环境说明"><textarea name="description" defaultValue={environment?.description} maxLength={1500} rows={2} /></Field>
      <Field label="新部署的全局参数">
        <select name="parameterStore" defaultValue={environment && !environment.localDeploymentParameters ? "runtime" : "environment"}>
          <option value="environment">使用本环境参数库</option>
          <option value="runtime">使用已登记的 Runtime</option>
        </select>
      </Field>
      <Field label="受保护策略">
        <label><input type="checkbox" name="protected" defaultChecked={Boolean(environment?.protected || environment?.class === "production")} /> 默认部署目标受保护（部署需走变更审批）</label>
      </Field>
      <Field label="维护与变更策略">
        <label><input type="checkbox" name="maintenanceReadOnly" defaultChecked={Boolean(environment?.maintenanceReadOnly)} /> 维护只读窗口</label>
        <label><input type="checkbox" name="changeApprovalRequired" defaultChecked={Boolean(environment?.changeApprovalRequired)} /> 默认要求变更审批</label>
      </Field>
      <ErrorMessage message={error} />
      <DialogActions close={close} busy={busy} label="保存环境" />
    </form>
  </Modal>;
}

function Environments({ user, onCreated }) {
  const [{ environments, loading, error }, setCatalog] = useSystemEnvironments(true);
  const [filter, setFilter] = useState("");
  const [editor, setEditor] = useState(null);
  const [registry, setRegistry] = useState(null);
  const [library, setLibrary] = useState(null);
  const [pending, setPending] = useState("");
  const [feedback, setFeedback] = useState({ message: "", error: "" });
  const term = filter.toLocaleLowerCase().trim();
  const filtered = environments.filter(item => item.name.toLocaleLowerCase().includes(term));

  function saved(environment) {
    setCatalog(state => {
      const selected = state.environments.some(item => item.id === environment.id && item.selected);
      const environments = state.environments.filter(item => item.id !== environment.id);
      environments.push({ ...environment, selected: environment.selected || selected });
      environments.sort((a, b) => a.name.localeCompare(b.name, "zh-CN"));
      return { ...state, environments };
    });
    if (!editor.environment) onCreated();
    setFeedback({ message: editor.environment ? "环境已更新。" : "环境已创建。", error: "" });
    setEditor(null);
  }

  async function edit(environment) {
    setPending(environment.id);
    setFeedback({ message: "", error: "" });
    try {
      setEditor({ environment: await api(environmentPath(environment.id)) });
    } catch (failure) {
      setFeedback({ message: "", error: failure.message });
    } finally {
      setPending("");
    }
  }

  async function editRegistry(environment) {
    setPending(environment.id);
    setFeedback({ message: "", error: "" });
    try {
      const settings = await api(environmentPath(environment.id) + "/registry");
      setRegistry({ environment, settings });
    } catch (failure) {
      setFeedback({ message: "", error: failure.message });
    } finally {
      setPending("");
    }
  }

  async function select(environment) {
    setPending(environment.id);
    setFeedback({ message: "", error: "" });
    try {
      await api("/session/environment", { method: "POST", body: { environmentId: environment.id } });
      setCatalog(state => ({
        ...state,
        environments: state.environments.map(item => ({ ...item, selected: item.id === environment.id })),
      }));
      setFeedback({ message: "当前环境已更新。", error: "" });
    } catch (failure) {
      setFeedback({ message: "", error: failure.message });
    } finally {
      setPending("");
    }
  }

  return <section className="sys-admin-panel" aria-label="环境列表">
    <div className="sys-admin-toolbar">
      <input className="sys-admin-search" type="search" aria-label="搜索环境" placeholder="按环境名称搜索" value={filter} onChange={event => setFilter(event.target.value)} />
      {user.isAdmin ? <button className="sys-admin-button is-primary" disabled={loading || !!pending} onClick={() => setEditor({})}>
        <Plus size={16} aria-hidden="true" />新建环境
      </button> : null}
    </div>
    <ErrorMessage message={error || feedback.error} />
    {feedback.message ? <p role="status" className="sys-admin-status">{feedback.message}</p> : null}
    <div className="sys-admin-table-wrap">
      <table className="sys-admin-table sys-admin-environments">
        <thead><tr><th scope="col">环境名称</th><th scope="col">环境类型</th><th scope="col" className="sys-admin-wide-cell">说明</th><th scope="col">操作</th></tr></thead>
        <tbody>
          {filtered.map(environment => <tr key={environment.id}>
            <td>
              <div className="sys-admin-name-group">
                <strong>{environment.name}</strong>
                {environment.selected ? <span className="sys-admin-tag">当前环境</span> : null}
              </div>
              <span className="sys-admin-compact-detail sys-admin-phone-detail">{environmentTypes[environment.class] || environment.class}</span>
              {environment.description ? <span className="sys-admin-compact-detail">{environment.description}</span> : null}
            </td>
            <td>{environmentTypes[environment.class] || environment.class}</td>
            <td className="sys-admin-wide-cell">{environment.description || "—"}</td>
            <td><div className="sys-admin-actions">
              {user.isAdmin ? <button className="sys-admin-link" disabled={!!pending} onClick={() => edit(environment)}>编辑</button> : null}
              {user.isAdmin || environment.role === "admin" ? <>
                <button className="sys-admin-link" disabled={!!pending} onClick={() => editRegistry(environment)}>镜像仓库</button>
                <a href={permissionsLink(environment.id)}>管理权限</a>
              </> : null}
              {environment.role ? <button className="sys-admin-link" disabled={!!pending} onClick={() => setLibrary(environment)}>交付文件</button> : null}
              {!environment.selected && environment.role ? <button className="sys-admin-link" disabled={!!pending} onClick={() => select(environment)}>设为当前</button> : null}
            </div></td>
          </tr>)}
          {!filtered.length && !error ? <EmptyRow columns={4}>{loading ? "正在读取环境…" : term ? "未找到匹配的环境" : "暂无可管理的环境"}</EmptyRow> : null}
        </tbody>
      </table>
    </div>
    {library ? <DeliveryFiles environment={library} close={() => setLibrary(null)} /> : null}
    {editor ? <EnvironmentEditor environment={editor.environment} close={() => setEditor(null)} saved={saved} /> : null}
    {registry ? <RegistryEditor {...registry} close={() => setRegistry(null)} saved={() => {
      setRegistry(null);
      setFeedback({ message: "镜像仓库已保存。", error: "" });
    }} /> : null}
  </section>;
}

function GrantEditor({ path, member, user, members, close, saved }) {
  const [account, setAccount] = useState(member || null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function search(event) {
    event.preventDefault();
    const username = new FormData(event.currentTarget).get("username").trim();
    if (!username) {
      setError("请输入完整登录名。");
      return;
    }
    setBusy(true);
    setError("");
    try {
      const result = await api(path + "/lookup?username=" + encodeURIComponent(username));
      if (result.id === user.id) {
        setError("请由其他管理员调整自己的环境权限。");
      } else if (members.some(existing => existing.id === result.id)) {
        setError("此账号已有授权，可在成员列表调整。");
      } else {
        setAccount(result);
      }
    } catch (failure) {
      setError(failure.message);
    } finally {
      setBusy(false);
    }
  }

  async function grant(event) {
    event.preventDefault();
    const role = new FormData(event.currentTarget).get("role");
    setBusy(true);
    setError("");
    try {
      const updated = await api(path + "/" + encodeURIComponent(account.id), { method: "PUT", body: { role } });
      saved(updated);
    } catch (failure) {
      setError(failure.message);
      setBusy(false);
    }
  }

  return <Modal className="sys-admin-modal" title={member ? "调整环境权限" : "添加环境成员"} close={() => { if (!busy) close(); }}>
    {account ? <form className="sys-admin-form" onSubmit={grant}>
      <dl className="sys-admin-account"><dt>账号</dt><dd>{account.name} <span>({account.username})</span></dd></dl>
      <Field label="环境角色"><select name="role" defaultValue={member?.role || "viewer"} autoFocus>
        <Options values={roles} />
      </select></Field>
      <ErrorMessage message={error} />
      <DialogActions close={close} busy={busy} label="保存授权" />
    </form> : <form className="sys-admin-form" onSubmit={search}>
      <Field label="登录名"><input name="username" maxLength={48} required autoComplete="off" autoFocus placeholder="输入完整登录名" /></Field>
      <ErrorMessage message={error} />
      <DialogActions close={close} busy={busy} label="查找账号" />
    </form>}
  </Modal>;
}

function RevokeEditor({ path, member, close, revoked }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function submit(event) {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      await api(path + "/" + encodeURIComponent(member.id), { method: "DELETE" });
      revoked(member.id);
    } catch (failure) {
      setError(failure.message);
      setBusy(false);
    }
  }

  return <Modal className="sys-admin-modal" title="撤销环境权限" close={() => { if (!busy) close(); }}>
    <form className="sys-admin-form" onSubmit={submit}>
      <p>撤销 {member.name}（{member.username}）在此环境的权限？</p>
      <ErrorMessage message={error} />
      <DialogActions close={close} busy={busy} label="确认撤销" />
    </form>
  </Modal>;
}

function EnvironmentMembers({ environment, user }) {
  const path = environmentPath(environment.id) + "/members";
  const [data, setData] = useState({ members: null, error: "" });
  const [dialog, setDialog] = useState(null);
  const [status, setStatus] = useState("");
  useEffect(() => {
    const request = new AbortController();
    api(path, { signal: request.signal })
      .then(members => setData({ members, error: "" }))
      .catch(error => {
        if (error.name !== "AbortError") setData({ members: null, error: error.message });
      });
    return () => request.abort();
  }, [path]);

  function saved(member) {
    setData(state => {
      const members = state.members.filter(existing => existing.id !== member.id);
      members.push(member);
      members.sort((a, b) => a.username.localeCompare(b.username));
      return { members, error: "" };
    });
    setDialog(null);
    setStatus("环境权限已保存。");
  }

  function revoked(id) {
    setData(state => ({ members: state.members.filter(member => member.id !== id), error: "" }));
    setDialog(null);
    setStatus("环境权限已撤销。");
  }

  return <>
    <div className="sys-admin-toolbar">
      <button className="sys-admin-button is-primary" disabled={!data.members} onClick={() => setDialog({ mode: "add" })}>
        <Plus size={16} aria-hidden="true" />添加成员
      </button>
    </div>
    {status ? <p role="status" className="sys-admin-status">{status}</p> : null}
    <ErrorMessage message={data.error} />
    <div className="sys-admin-table-wrap">
      <table className="sys-admin-table sys-admin-members">
        <thead><tr><th scope="col">登录名</th><th scope="col" className="sys-admin-wide-cell">姓名</th><th scope="col">环境角色</th><th scope="col" className="sys-admin-wide-cell">账号状态</th><th scope="col">操作</th></tr></thead>
        <tbody>
          {data.members?.map(member => <tr key={member.id}>
            <td>
              <strong>{member.username}</strong>
              <span className="sys-admin-compact-detail">{member.name} · {accountStates[member.status] || "—"}</span>
              <span className="sys-admin-compact-detail sys-admin-phone-detail">{roles[member.role] || member.role}</span>
            </td>
            <td className="sys-admin-wide-cell">{member.name}</td>
            <td>{roles[member.role] || member.role}</td>
            <td className="sys-admin-wide-cell">{accountStates[member.status] || "—"}</td>
            <td>{member.id === user.id ? "—" : <div className="sys-admin-actions">
              {member.status !== "disabled" ? <button className="sys-admin-link" onClick={() => setDialog({ mode: "edit", member })}>调整权限</button> : null}
              <button className="sys-admin-link" onClick={() => setDialog({ mode: "revoke", member })}>撤销权限</button>
            </div>}</td>
          </tr>)}
          {!data.members?.length && !data.error ? <EmptyRow columns={5}>{data.members ? "暂无环境成员" : "正在读取环境成员…"}</EmptyRow> : null}
        </tbody>
      </table>
    </div>
    {dialog?.mode === "revoke" ? <RevokeEditor path={path} member={dialog.member} close={() => setDialog(null)} revoked={revoked} /> : null}
    {dialog && dialog.mode !== "revoke" ? <GrantEditor path={path} member={dialog.member} user={user} members={data.members} close={() => setDialog(null)} saved={saved} /> : null}
  </>;
}

function ApplicationPermissions({ environmentID, requestedApp }) {
  const [data, setData] = useState({ applications: null, error: "" });
  const [app, setApp] = useState(null);
  const [status, setStatus] = useState("");
  const target = useRef(null);
  const loaded = data.applications !== null;

  useEffect(() => {
    const request = new AbortController();
    api("/environments/" + encodeURIComponent(environmentID) + "/settings", { signal: request.signal })
      .then(result => setData({ applications: result.applications || [], error: "" }))
      .catch(error => {
        if (error.name !== "AbortError") setData({ applications: null, error: error.message });
      });
    return () => request.abort();
  }, [environmentID]);

  useEffect(() => {
    if (loaded && requestedApp) target.current?.scrollIntoView({ block: "nearest" });
  }, [loaded, requestedApp]);

  function saved(updated) {
    setData(state => ({
      ...state,
      applications: state.applications.map(item => item.slug === updated.slug ? updated : item),
    }));
    setStatus("应用部署授权已保存。");
  }

  return <section className="sys-admin-panel" aria-labelledby="sys-admin-applications-title">
    <h2 id="sys-admin-applications-title">应用部署授权</h2>
    {status ? <p role="status" className="sys-admin-status">{status}</p> : null}
    <ErrorMessage message={data.error} />
    <div className="sys-admin-table-wrap">
      <table className="sys-admin-table">
        <thead><tr><th scope="col">应用名称</th><th scope="col" className="sys-admin-wide-cell">应用标识</th><th scope="col">部署范围</th><th scope="col">操作</th></tr></thead>
        <tbody>
          {data.applications?.map(item => {
            const highlighted = item.slug === requestedApp;
            return <tr key={item.slug} ref={highlighted ? target : null} className={highlighted ? "is-targeted" : undefined}>
              <td>
                {item.name}{item.archived ? "（已归档）" : ""}
                <span className="sys-admin-compact-detail">{item.slug}</span>
                <span className="sys-admin-compact-detail sys-admin-phone-detail">{item.restricted ? "限指定操作员" : "所有环境操作员"}</span>
              </td>
              <td className="sys-admin-wide-cell">{item.slug}</td>
              <td>{item.restricted ? "限指定操作员" : "所有环境操作员"}</td>
              <td><button className="sys-admin-link" aria-label="编辑部署授权" onClick={() => setApp(item)}>编辑授权</button></td>
            </tr>;
          })}
          {!data.applications?.length && !data.error ? <EmptyRow columns={4}>{loaded ? "此环境暂无应用" : "正在读取应用…"}</EmptyRow> : null}
        </tbody>
      </table>
    </div>
    {app ? <Grants environmentID={environmentID} app={app} close={() => setApp(null)} saved={saved} /> : null}
  </section>;
}

const permissionTasks = [
  { id: "members", label: "环境成员" },
  { id: "policies", label: "业务访问规则" },
  { id: "applications", label: "应用部署授权" },
];

function Permissions({ user, route, navigate }) {
  const [catalog, setCatalog] = useState({ environments: null, error: "" });
  useEffect(() => {
    const request = new AbortController();
    api(user.isAdmin ? environmentsPath : "/environments", { signal: request.signal })
      .then(items => setCatalog({
        environments: user.isAdmin ? items : items.filter(item => item.role === "admin"),
        error: "",
      }))
      .catch(error => {
        if (!request.signal.aborted) setCatalog({ environments: [], error: error.message });
      });
    return () => request.abort();
  }, [user.isAdmin]);

  const { environments, error } = catalog;
  if (error) return <ErrorMessage message={error} />;
  if (!environments) return <p role="status">正在读取环境…</p>;

  const explicitScope = route.environment !== null;
  const environment = explicitScope ? environments.find(item => item.id === route.environment) :
    environments.find(item => item.selected) || environments[0];
  const tasks = permissionTasks.filter(item => item.id !== "applications" || environment?.role === "admin");

  function choose(event) {
    const id = event.target.value;
    if (id) navigate(permissionsLink(id, route.view, route.catalog));
  }

  function openTask(event, href) {
    if (event.button !== 0 || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
    event.preventDefault();
    navigate(href);
  }

  return <>
    {environments.length > 0 && <div className="sys-admin-panel sys-admin-permission-header">
      <div className="sys-admin-toolbar">
        <Field label="授权环境"><select value={environment?.id || ""} title={environment?.name} onChange={choose}>
          {!environment && <option value="" disabled>请选择环境</option>}
          {environments.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
        </select></Field>
      </div>
      {environment && <nav className="sys-admin-permission-nav" aria-label="环境授权任务">
        {tasks.map(task => {
          const href = permissionsLink(environment.id, task.id, route.catalog, task.id === route.view ? route.app : "");
          return <a key={task.id} href={href} aria-current={task.id === route.view ? "page" : undefined}
            onClick={event => openTask(event, href)}>{task.label}</a>;
        })}
      </nav>}
    </div>}
    {!environment && <p role="status">{explicitScope ? "链接中的环境不存在或您没有该环境的管理权限。" : "您暂无可管理权限的环境。"}</p>}
    {environment && route.view === "members" && <section className="sys-admin-panel" aria-labelledby="sys-admin-members-title">
      <h2 id="sys-admin-members-title">环境成员授权</h2>
      <EnvironmentMembers key={environment.id} environment={environment} user={user} />
    </section>}
    {environment && route.view === "policies" && <AccessPolicies key={environment.id} environment={environment}
      kind={route.catalog} choose={kind => navigate(permissionsLink(environment.id, "policies", kind))} />}
    {environment && route.view === "applications" && (environment.role === "admin" ?
      <ApplicationPermissions key={environment.id} environmentID={environment.id} requestedApp={route.app} /> :
      <p role="status">应用部署授权需要该环境的管理员成员权限。</p>)}
  </>;
}

export function SystemAdmin({ route, navigate }) {
  const { section } = route;
  const [session, setSession] = useState({ actor: null, error: "" });
  const [hasEnvironment, setHasEnvironment] = useState(null);
  const [scheduleEntry, setScheduleEntry] = useState(null);
  const [saltEntry, setSaltEntry] = useState(null);
  useEffect(() => {
    const request = new AbortController();
    const options = { signal: request.signal };
    api("/bootstrap", options)
      .then(({ user }) => {
        if (!user) {
          const destination = location.pathname + location.search + location.hash;
          location.replace("/login?returnTo=" + encodeURIComponent(destination));
          return;
        }
        setSession({ actor: user, error: "" });
        if (user.isAdmin) {
          api("/environments", options)
            .then(environments => setHasEnvironment(current => current || environments.length > 0))
            .catch(() => { /* The portal resolves the destination if the membership request fails. */ });
        }
      })
      .catch(error => {
        if (error.name !== "AbortError") setSession({ actor: null, error: error.message });
      });
    return () => request.abort();
  }, []);

  const { actor } = session;
  const home = hasEnvironment === false ? environmentHome : portalHome;
  const current = section === "schedules"
    ? schedulingSection
    : section === "saltMinions"
      ? saltSection
      : section === "componentTemplates"
        ? componentTemplatesSection
        : section === "specHistory"
          ? specHistorySection
          : section === "integrations"
            ? integrationsSection
            : sections[section];
  useEffect(() => {
    if (!actor) return;
    setScheduleEntry(null);
    setSaltEntry(null);
    const request = new AbortController();
    api("/environments", { signal: request.signal })
      .then(environments => {
        const explicitlyScoped = route.environment != null;
        const environment = explicitlyScoped
          ? environments.find(item => item.id === route.environment) : environments.find(item => item.selected);
        const saltEnvironment = explicitlyScoped || environment?.role === "admin" ? environment : environments.find(item => item.role === "admin");
        if (!request.signal.aborted && saltEnvironment?.role === "admin") setSaltEntry(saltMinionLink(saltEnvironment.id));
        if (!environment) return;
        // The existing directory controls whether the stock or customized entry is published.
        return fetch("/liveops/system/api/menu/root", {
          method: "POST", headers: { "Content-Type": "application/json", "X-HiOPS-Environment": environment.id },
          body: "{}", signal: request.signal,
        }).then(response => response.ok ? response.json() : null).then(menu => {
          const root = menu?.listDto?.find(item => item.enabled && item.url && new URL(item.url, location.origin + "/liveops/").pathname === systemHome);
          const enabledEntry = items => {
            for (const item of items || []) {
              if (!item.enabled) continue;
              if (item.url === schedulesHash.slice(1)) return item;
              const descendant = enabledEntry(item.children);
              if (descendant) return descendant;
            }
          };
          const entry = enabledEntry(root?.children);
          if (entry) setScheduleEntry({ name: entry.name, href: schedulesLink(environment.id) });
        });
      })
      .catch(() => { /* The page and compatible bookmarks keep their own authorization. */ });
    return () => request.abort();
  }, [actor, section, route.environment]);
  const currentURL = location.pathname + location.search + location.hash;
  useEffect(() => {
    document.title = current.title + " · 运维平台";
  }, [current]);

  let content;
  if (session.error) content = <ErrorMessage message={session.error} />;
  else if (!actor) content = <p role="status">正在读取账号…</p>;
  else if (current === schedulingSection) content = <Schedules user={actor} route={route} navigate={navigate} />;
  else if (current === saltSection) content = <SaltMinions route={route} navigate={navigate} />;
  else if (current === componentTemplatesSection) content = <ComponentTemplatesWorkbench />;
  else if (current === specHistorySection) content = <SpecHistoryWorkbench />;
  else if (current === integrationsSection) content = <SystemIntegrationsWorkbench />;
  else if (current === sections.users) {
    content = actor.isAdmin ? <Directory user={actor} /> : <p>此页面需要平台管理员权限。</p>;
  } else if (current === sections.hostSoftware) content = <HostSoftware user={actor} route={route} navigate={navigate} />;
  else if (current === sections.permissions) content = <Permissions user={actor} route={route} navigate={navigate} />;
  else content = <Environments user={actor} onCreated={() => setHasEnvironment(true)} />;

  return <div className="sys-admin">
    <header className="sys-admin-header">
      <a className="sys-admin-logo" aria-label={home === environmentHome ? "系统管理首页" : "运维平台 首页"} href={home}>
        <img src="/assets/hiops-icon.svg" alt="" width="40" height="26" />
      </a>
      <a className="sys-admin-brand" href={systemHome}>系统管理</a>
      {actor ? <a className="sys-admin-profile" href={accountHome} aria-label="个人账号">
        <UserRound size={16} aria-hidden="true" /><span>{actor.username}</span>
      </a> : null}
    </header>
    <div className="sys-admin-layout">
      <aside className="sys-admin-sidebar">
        <a className="sys-admin-home" href={systemHome}><Settings size={16} aria-hidden="true" />系统设置</a>
        <nav aria-label="系统管理">
          {Object.entries(sections).map(([key, item]) => (
            key !== "users" || actor?.isAdmin ? <a key={key} href={item === current && section === "permissions" ? currentURL : systemHome + item.hash} aria-current={item === current ? "page" : undefined}>
              <item.icon size={16} aria-hidden="true" />{item.title}
            </a> : null
          ))}
          {saltEntry && <a href={current === saltSection ? currentURL : saltEntry} aria-current={current === saltSection ? "page" : undefined}>
            <Network size={16} aria-hidden="true" />{saltSection.title}
          </a>}
          {scheduleEntry ? <a href={current === schedulingSection ? currentURL : scheduleEntry.href} aria-current={current === schedulingSection ? "page" : undefined}>
            <CalendarClock size={16} aria-hidden="true" />{scheduleEntry.name}
          </a> : null}
          {actor && hasEnvironment !== false ? <a href={systemHome + componentTemplatesHash} aria-current={current === componentTemplatesSection ? "page" : undefined}><Blocks size={16} aria-hidden="true" />{componentTemplatesSection.title}</a> : null}
          {actor && hasEnvironment !== false ? <a href={systemHome + specHistoryHash} aria-current={current === specHistorySection ? "page" : undefined}><Layers size={16} aria-hidden="true" />{specHistorySection.title}</a> : null}
          {actor && hasEnvironment !== false ? <a href={systemHome + integrationsHash} aria-current={current === integrationsSection ? "page" : undefined}><HardDrive size={16} aria-hidden="true" />{integrationsSection.title}</a> : null}
          {actor && hasEnvironment !== false ? <a href={systemHome + "#/admin/dict"}><BookOpen size={16} aria-hidden="true" />业务字典</a> : null}
          {actor?.isAdmin ? <a href={systemHome + "#/admin/sysLog"}><History size={16} aria-hidden="true" />操作日志</a> : null}
          {actor?.isAdmin ? <a href={systemHome + "#/admin/column"}><LayoutList size={16} aria-hidden="true" />栏目管理</a> : null}
        </nav>
      </aside>
      <main className="sys-admin-main">
        <h1 className="sys-admin-title">{current.title}</h1>
        {content}
      </main>
    </div>
  </div>;
}
