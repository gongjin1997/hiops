import React, { useEffect, useRef, useState } from "react";
import { schedulesLink } from "./entry-path";
import { api, Field, Modal } from "./shared";

const stateLabels = { active: "启用", paused: "已暂停", completed: "已处理", started: "编排已受理", skipped: "已跳过", blocked: "受阻" };
const kindLabels = { once: "执行一次", daily: "每日执行" };
const actionLabels = { pause: "暂停", resume: "恢复", runs: "立即执行", replay: "重新受理" };
const writable = role => role === "operator" || role === "admin";
const minuteFormat = new Intl.DateTimeFormat("zh-CN", { dateStyle: "short", timeStyle: "short", timeZone: "UTC" });
const instant = value => value ? minuteFormat.format(new Date(value)) + " UTC" : "—";
const schedulePath = id => "/environments/" + encodeURIComponent(id);
const post = { method: "POST" };

function useScheduleQuery(path) {
  const [revision, setRevision] = useState(0);
  const [result, setResult] = useState(null);
  useEffect(() => {
    if (!path) return;
    const request = new AbortController();
    api(path, { signal: request.signal })
      .then(data => setResult({ path, revision, data }))
      .catch(error => { if (error.name !== "AbortError") setResult({ path, revision, error: error.message }); });
    return () => request.abort();
  }, [path, revision]);
  const current = result?.path === path && result?.revision === revision ? result : null;
  return { ...current, loading: !!path && !current, refresh: () => setRevision(value => value + 1) };
}

function QueryFeedback({ query, loading }) {
  if (query.error) return <p role="alert" className="sys-admin-error">{query.error}</p>;
  if (query.loading) return <p role="status">{loading}</p>;
  return null;
}

function requestKey() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, "0")).join("");
}

function DialogButtons({ close, busy, label }) {
  return <footer>
    <button type="button" className="sys-admin-button" onClick={close} disabled={busy}>取消</button>
    <button className="sys-admin-button is-primary" disabled={busy}>{label}</button>
  </footer>;
}

const deploySteps = template => template?.spec.steps.filter(step => step.kind === "deploy") || [];
const sameNodes = (first, second) => JSON.stringify([...first].sort()) === JSON.stringify([...second].sort());

function ScheduleStepBindings({ step, path, artifacts, configs, nodes, binding, change }) {
  const { release } = step;
  const [configSet, setConfigSet] = useState("");
  const configOptions = (configs.data?.items || []).filter(item => item.environment === release.environment);
  const versions = useScheduleQuery(configSet ? path + "/configs/" + encodeURIComponent(configSet) + "/versions" : "");
  const nodeOptions = (nodes.data?.items || []).filter(item => item.environment === release.environment && !item.disabledAt);
  const selectedNodes = binding.nodeIds;
  const artifactOptions = artifacts.data?.items || [];
  const selectedArtifact = artifactOptions.find(item => item.id === release.artifactId);
  const selectedConfig = configOptions.find(item => item.versionId === release.configVersionId);
  const nodeSummary = release.nodeIds.map(id => nodeOptions.find(node => node.id === id)?.name || id).join("、");

  function changeConfig(set) {
    setConfigSet(set);
    change({ configVersionId: undefined });
  }

  return <fieldset className="schedule-step">
    <legend>{step.key}（{release.application} · {release.environment}）</legend>
    <Field label="软件制品"><select value={binding.artifactId || ""} onChange={event => change({artifactId: event.target.value || undefined})}>
      <option value="">沿用模板 · {selectedArtifact ? selectedArtifact.name + " " + selectedArtifact.version : release.artifactId}</option>
      {artifactOptions.filter(item => item.id !== release.artifactId).map(item =>
        <option key={item.id} value={item.id}>{item.name} {item.version} · {item.filename}</option>
      )}
    </select></Field>
    <Field label="配置集"><select value={configSet} onChange={event => changeConfig(event.target.value)}>
      <option value="">沿用模板 · {selectedConfig ? selectedConfig.name + "（版本 " + selectedConfig.version + "）" : release.configVersionId}</option>
      {configOptions.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
    </select></Field>
    {configSet && <>
      <QueryFeedback query={versions} loading="正在读取配置版本…" />
      {versions.data && <Field label="配置版本"><select value={binding.configVersionId || ""} onChange={event => change({configVersionId: event.target.value || undefined})}>
        <option value="">沿用模板版本</option>
        {versions.data.items.filter(item => item.environment === release.environment && item.versionId !== release.configVersionId)
          .map(item => <option key={item.versionId} value={item.versionId}>版本 {item.version}</option>)}
      </select></Field>}
    </>}
    <label className="schedule-node-toggle"><input type="checkbox" checked={!!selectedNodes}
      onChange={event => change({nodeIds: event.target.checked ? release.nodeIds.filter(id => nodeOptions.some(item => item.id === id)) : undefined})} />
      指定部署节点</label>
    {selectedNodes ? <div className="schedule-node-options" role="group" aria-label="可选部署节点">
      {nodeOptions.length ? nodeOptions.map(item => <label key={item.id}>
        <input type="checkbox" checked={selectedNodes.includes(item.id)} onChange={event => change({
          nodeIds: event.target.checked ? [...selectedNodes, item.id] : selectedNodes.filter(id => id !== item.id),
        })} />{item.name}
      </label>) : <p>此部署目标暂无可选节点。</p>}
    </div> : <p>沿用模板节点 · {nodeSummary}</p>}
  </fieldset>;
}

function DeploymentParameters({ path, steps, bindings, change }) {
  const [expanded, setExpanded] = useState(false);
  const readPath = expanded ? path : "";
  const artifacts = useScheduleQuery(readPath && readPath + "/artifacts");
  const configs = useScheduleQuery(readPath && readPath + "/configs");
  const nodes = useScheduleQuery(readPath && readPath + "/nodes");
  if (!steps.length) return null;
  return <details onToggle={event => { if (event.currentTarget.open) setExpanded(true); }}>
    <summary>部署参数（可选）</summary>
    {expanded && <>
      <QueryFeedback query={artifacts} loading="正在读取制品…" />
      <QueryFeedback query={configs} loading="正在读取配置…" />
      <QueryFeedback query={nodes} loading="正在读取节点…" />
      {artifacts.data && configs.data && nodes.data && steps.map(step => <ScheduleStepBindings key={step.key} step={step} path={path}
        artifacts={artifacts} configs={configs} nodes={nodes} binding={bindings[step.key] || {}}
        change={fields => change(step.key, fields)} />)}
    </>}
  </details>;
}

function ScheduleEditor({ path, environment, close, saved }) {
  const workflows = useScheduleQuery(path + "/workflows");
  const templates = (workflows.data?.templates || []).filter(template =>
    template.spec?.steps?.length && template.spec.steps.every(step => step.kind === "deploy" || step.kind === "checkpoint"));
  const [templateIndex, setTemplateIndex] = useState("0");
  const [bindings, setBindings] = useState({});
  const [pending, setPending] = useState(false);
  const [unconfirmed, setUnconfirmed] = useState(false);
  const [error, setError] = useState("");
  const attempt = useRef(null);
  const template = templates[Number(templateIndex)];
  const steps = deploySteps(template);

  function changeBinding(key, fields) {
    setBindings(current => ({ ...current, [key]: { ...current[key], ...fields } }));
  }

  async function submit(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    if (!template || pending) return;
    if (!unconfirmed) {
      const changed = {};
      for (const { key, release } of steps) {
        const { artifactId, configVersionId, nodeIds } = bindings[key] || {};
        const fields = {};
        if (artifactId) fields.artifactId = artifactId;
        if (configVersionId) fields.configVersionId = configVersionId;
        if (nodeIds && !sameNodes(nodeIds, release.nodeIds)) {
          if (!nodeIds.length || nodeIds.length > 100) {
            setError(key + " 需选择 1 至 100 个部署节点。");
            return;
          }
          fields.nodeIds = [...nodeIds].sort();
        }
        if (Object.keys(fields).length) changed[key] = fields;
      }
      const body = {
        name: form.get("name"), templateId: template.id, revision: template.revision,
        kind: form.get("kind"), timezone: form.get("timezone"), localStart: form.get("localStart"),
        missedPolicy: form.get("missedPolicy"), bindings: changed,
      };
      const fingerprint = JSON.stringify(body);
      if (attempt.current?.fingerprint !== fingerprint) attempt.current = { body, fingerprint, key: requestKey() };
    }
    setPending(true);
    setError("");
    try {
      const { body, key } = attempt.current;
      const result = await api(path + "/schedules", { ...post, body, headers: { "Idempotency-Key": key } });
      saved(result);
    } catch (failure) {
      const unknown = unconfirmed || !failure.status || failure.status >= 500;
      setUnconfirmed(unknown);
      setError(unknown ? "未收到明确的创建回执，可用同一请求重试。" : failure.message);
    } finally {
      setPending(false);
    }
  }

  return <Modal title="新建定时任务" className="sys-admin-modal" close={() => { if (!pending) close(); }}>
    <p>环境：{environment.name}</p>
    <QueryFeedback query={workflows} loading="正在读取工作流模板…" />
    {workflows.data && (!templates.length ? <p>此环境暂无可定时执行的工作流模板。</p> :
      <form onSubmit={submit}>
        <fieldset disabled={pending || unconfirmed} className="schedule-fields">
          <Field label="任务名称"><input name="name" required maxLength={150} autoFocus /></Field>
          <Field label="工作流模板与固定修订"><select value={templateIndex} onChange={event => {
            setTemplateIndex(event.target.value);
            setBindings({});
            setError("");
          }}>
            {templates.map((template, index) => <option key={template.id + ":" + template.revision} value={index}>
              {template.name}（修订 {template.revision}）
            </option>)}
          </select></Field>
          <Field label="规则"><select name="kind"><option value="once">执行一次</option><option value="daily">每日执行</option></select></Field>
          <Field label="首次运行时间（计划时区）"><input name="localStart" type="datetime-local" required /></Field>
          <Field label="时区（IANA）"><input name="timezone" defaultValue={Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC"} required maxLength={100} /></Field>
          <Field label="错过调度时"><select name="missedPolicy"><option value="latest">执行最近一次</option><option value="skip">跳过</option></select></Field>
          <DeploymentParameters key={templateIndex} path={path} steps={steps} bindings={bindings} change={changeBinding} />
        </fieldset>
        {error && <p role="alert" className="sys-admin-error">{error}</p>}
        <DialogButtons close={close} busy={pending} label={unconfirmed ? "重试创建" : "创建"} />
      </form>)}
  </Modal>;
}

function RunDialog({ action, close, submit }) {
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const key = useRef(null);
  async function confirm(event) {
    event.preventDefault();
    if (!key.current) key.current = requestKey();
    setPending(true);
    setError("");
    try {
      await submit(key.current);
    } catch (failure) {
      setError(failure.message);
    } finally {
      setPending(false);
    }
  }
  return <Modal title={actionLabels[action.kind]} className="sys-admin-modal" close={() => { if (!pending) close(); }}>
    <form onSubmit={confirm}>
      <p>环境：{action.environment.name}　任务：{action.schedule.name}</p>
      {error && <p role="alert" className="sys-admin-error">{error}</p>}
      <DialogButtons close={close} busy={pending} label="确认" />
    </form>
  </Modal>;
}

function ScheduleHistory({ data, allowed, run }) {
  return <section className="sys-admin-panel" aria-label="运行历史">
    <h2>{data.schedule.name}的运行历史</h2>
    {Object.keys(data.schedule.bindings || {}).length > 0 && <details>
      <summary>已保存的部署参数</summary>
      <dl className="schedule-binding-summary">
        {Object.entries(data.schedule.bindings).map(([step, value]) => <React.Fragment key={step}>
          <dt>{step}</dt>
          {value.artifactId && <dd>软件制品 ID：{value.artifactId}</dd>}
          {value.configVersionId && <dd>配置版本 ID：{value.configVersionId}</dd>}
          {value.nodeIds?.length > 0 && <dd>节点 ID：{value.nodeIds.join("、")}</dd>}
        </React.Fragment>)}
      </dl>
    </details>}
    {data.occurrences.length === 0 ? <p>暂无运行记录。</p> :
      <div className="sys-admin-table-wrap"><table className="sys-admin-table">
        <thead><tr><th>触发方式</th><th className="sys-admin-wide-cell">时间（UTC）</th><th className="sys-admin-wide-cell">状态</th><th>详情</th><th>操作</th></tr></thead>
        <tbody>{data.occurrences.map(item => <tr key={item.id}>
          <td>{item.trigger === "manual" ? "手动" : "定时"}</td>
          <td>{instant(item.scheduledAt ?? item.createdAt)}{item.skippedThrough && <> 至 {instant(item.skippedThrough)}</>}</td>
          <td>{stateLabels[item.state] || item.state}</td>
          <td>{item.blockedReason || item.reason}{item.workflowRunId && <div>运行编号 {item.workflowRunId}</div>}</td>
          <td>{allowed && item.state === "blocked" && <button className="sys-admin-link" onClick={() => run(data.schedule, "replay", item.id)}>重新受理</button>}</td>
        </tr>)}</tbody>
      </table></div>}
  </section>;
}

function EnvironmentSchedules({ environment, user }) {
  const path = schedulePath(environment.id);
  const list = useScheduleQuery(path + "/schedules");
  const [selected, setSelected] = useState("");
  const detailsPath = selected ? path + "/schedules/" + encodeURIComponent(selected) : "";
  const details = useScheduleQuery(detailsPath);
  const [editor, setEditor] = useState(false);
  const [action, setAction] = useState(null);
  const [feedback, setFeedback] = useState("");
  const canManage = schedule => environment.role === "admin" || environment.role === "operator" && user.id === schedule.ownerId;

  function run(schedule, kind, occurrence) {
    setFeedback("");
    setAction({ environment, schedule, kind, occurrence });
  }

  async function submit(key) {
    const rowPath = path + "/schedules/" + encodeURIComponent(action.schedule.id);
    const endpoint = action.kind === "replay" ? "runs/" + encodeURIComponent(action.occurrence) + "/replay" : action.kind;
    const result = await api(rowPath + "/" + endpoint, { ...post, headers: { "Idempotency-Key": key } });
    setFeedback(action.kind === "pause" ? "任务已暂停。" : action.kind === "resume" ? "任务已恢复。" :
      stateLabels[result.state] + (result.blockedReason ? "：" + result.blockedReason : "。"));
    if (action.kind === "runs" || action.kind === "replay") setSelected(action.schedule.id);
    setAction(null);
    list.refresh();
    details.refresh();
  }

  return <>
    <div className="sys-admin-toolbar">
      <button className="sys-admin-button" onClick={() => {list.refresh(); details.refresh();}}>刷新</button>
      {writable(environment.role) && <button className="sys-admin-button is-primary" onClick={() => setEditor(true)}>新建定时任务</button>}
    </div>
    {feedback && <p role="status" className="sys-admin-status">{feedback}</p>}
    <QueryFeedback query={list} loading="正在读取定时任务…" />
    {list.data && <div className="sys-admin-table-wrap"><table className="sys-admin-table" aria-label="定时任务列表">
      <thead><tr><th>任务名称</th><th className="sys-admin-wide-cell">工作流模板</th><th className="sys-admin-wide-cell">规则</th><th>下一次运行（UTC）</th><th>状态</th><th>操作</th></tr></thead>
      <tbody>{list.data.length ? list.data.map(row => <tr key={row.id}>
        <td>{row.name}</td><td>{row.templateName}（修订 {row.revision}）</td>
        <td>{kindLabels[row.kind]}<br />{row.localStart.replace("T", " ")} {row.timezone}</td>
        <td>{row.state === "active" ? instant(row.nextRunAt) : "—"}</td>
        <td>{stateLabels[row.state] || row.state}</td>
        <td><div className="sys-admin-actions">
          <button className="sys-admin-link" aria-label={row.name + "运行历史"} onClick={() => {setSelected(row.id); details.refresh();}}>历史</button>
          {canManage(row) && <>
            {row.state === "active" && <button className="sys-admin-link" onClick={() => run(row, "pause")}>暂停</button>}
            {row.state === "paused" && <button className="sys-admin-link" onClick={() => run(row, "resume")}>恢复</button>}
            <button className="sys-admin-link" onClick={() => run(row, "runs")}>立即执行</button>
          </>}
        </div></td>
      </tr>) : <tr><td colSpan={6} className="sys-admin-empty">此环境暂无定时任务。</td></tr>}</tbody>
    </table></div>}
    <QueryFeedback query={details} loading="正在读取运行历史…" />
    {details.data && <ScheduleHistory data={details.data} allowed={canManage(details.data.schedule)} run={run} />}
    {editor && <ScheduleEditor path={path} environment={environment} close={() => setEditor(false)}
      saved={() => {setEditor(false); setFeedback("定时任务已创建。"); list.refresh();}} />}
    {action && <RunDialog action={action} close={() => setAction(null)} submit={submit} />}
  </>;
}

export function Schedules({ user, route, navigate }) {
  const catalog = useScheduleQuery("/environments");
  const environments = catalog.data || [];
  const environment = route.environment === null ? environments.find(item => item.selected) :
    environments.find(item => item.id === route.environment);
  return <section className="sys-admin-panel" aria-label="环境定时任务">
    <QueryFeedback query={catalog} loading="正在读取环境…" />
    {catalog.data && <>
      {environments.length > 0 && <div className="sys-admin-toolbar">
        <Field label="定时任务环境"><select value={environment?.id || ""} onChange={event => navigate(schedulesLink(event.target.value))}>
          {!environment && <option value="" disabled>请选择授权环境</option>}
          {environments.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
        </select></Field>
      </div>}
      {!environment && <p role="status">{route.environment === null ? "您暂无可访问的环境。" : "链接中的环境不存在或您没有访问权限。"}</p>}
      {environment && <EnvironmentSchedules key={environment.id} environment={environment} user={user} />}
    </>}
  </section>;
}
