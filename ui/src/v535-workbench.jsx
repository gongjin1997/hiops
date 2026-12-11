import React, { useEffect, useRef, useState } from "react";
import { Download, Play, Plus, RefreshCw, Upload } from "lucide-react";
import { api, Field, Modal } from "./shared";

async function legacyRequest(path, { method = "GET", environment, body, signal } = {}) {
  const headers = {};
  if (environment) headers["X-HiOPS-Environment"] = environment;
  const init = { method, credentials: "same-origin", headers, signal };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }
  const response = await fetch(path, init);
  const data = await response.json().catch(() => ({}));
  if (!response.ok) {
    const errMsg = typeof data.error === "object" ? data.error?.message : data.error;
    throw new Error(errMsg || data.msg || data.message || "请求失败 " + response.status);
  }
  if (data.code && data.code !== "200") {
    throw new Error(data.msg || data.message || "操作失败 " + data.code);
  }
  return data;
}

function useSelectableEnvironments() {
  const [state, setState] = useState({ loading: true, environments: [], selected: "", error: "" });
  useEffect(() => {
    const controller = new AbortController();
    const requested = new URLSearchParams(location.search).get("viewEnvironment");
    api("/environments", { signal: controller.signal })
      .then(list => {
        const current = (requested && list.find(item => item.id === requested))
          || list.find(item => item.selected)
          || list[0];
        setState({ loading: false, environments: list, selected: current?.id || "", error: "" });
      })
      .catch(error => {
        if (error.name !== "AbortError") setState({ loading: false, environments: [], selected: "", error: error.message });
      });
    return () => controller.abort();
  }, []);
  return [state, id => setState(prev => ({ ...prev, selected: id }))];
}

function EnvironmentSelector({ environments, value, onChange }) {
  if (!environments.length) return null;
  return <label className="field">
    <span>当前环境</span>
    <select value={value} onChange={event => onChange(event.target.value)} aria-label="当前环境">
      {environments.map(env => <option key={env.id} value={env.id}>{env.name}</option>)}
    </select>
  </label>;
}

function ComponentTemplateModal({ item, environment, close, saved }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const isEdit = Boolean(item?.id);
  const isDisabled = Boolean(item?.disabled || item?.status === "已停用");

  async function submit(event) {
    event.preventDefault();
    if (isDisabled) return;
    const values = new FormData(event.currentTarget);
    const payload = {
      code: values.get("code").trim(),
      name: values.get("name").trim(),
      type: values.get("type"),
      group: values.get("group").trim(),
      contentType: values.get("contentType"),
      content: values.get("content"),
      desc: values.get("desc").trim(),
    };
    if (isEdit) payload.id = item.id;
    setBusy(true);
    setError("");
    try {
      await legacyRequest(
        "/liveops/opsAppDeploy/api/component/template/" + (isEdit ? "update" : "save"),
        { method: "POST", environment, body: payload },
      );
      saved();
    } catch (failure) {
      setError(failure.message);
      setBusy(false);
    }
  }

  return <Modal className="sys-admin-modal" title={isDisabled ? "查看组件模板（已停用）" : (isEdit ? "编辑组件模板" : "新建组件模板")} close={() => { if (!busy) close(); }}>
    <form className="sys-admin-form" onSubmit={submit}>
      {isDisabled ? <p role="status" className="sys-admin-registry-note">{item?.retiredReason || "该组件模板已停用，仅支持查看或删除，不可编辑或使用。"}</p> : null}
      <Field label="模板编码"><input name="code" defaultValue={item?.code || ""} maxLength={64} required disabled={isDisabled} autoFocus={!isDisabled} /></Field>
      <Field label="模板名称"><input name="name" defaultValue={item?.name || ""} maxLength={64} required disabled={isDisabled} /></Field>
      <Field label="模板类型">
        <select name="type" defaultValue={isDisabled ? (item?.type || "已停用") : "通用"} disabled={isDisabled}>
          {isDisabled ? <option value={item?.type || "已停用"}>{item?.type || "已停用"}（已停用）</option> : <option value="通用">通用</option>}
        </select>
      </Field>
      <Field label="分组"><input name="group" defaultValue={item?.group || ""} maxLength={64} placeholder="例如 database / registry" disabled={isDisabled} /></Field>
      <Field label="内容格式">
        <select name="contentType" defaultValue={item?.contentType || "JSON"} disabled={isDisabled}>
          {isDisabled && item?.contentType && item.contentType !== "JSON" && item.contentType !== "YAML"
            ? <option value={item.contentType}>{item.contentType}（已停用）</option>
            : null}
          <option value="JSON">JSON</option>
          <option value="YAML">YAML</option>
        </select>
      </Field>
      <Field label="模板内容">
        <textarea name="content" className="sys-admin-json" defaultValue={item?.content || '{\n  "stepType": "sqlTool",\n  "sqlVersion": "v1.0.0"\n}'} rows={6} spellCheck={false} required disabled={isDisabled} />
      </Field>
      <Field label="说明"><textarea name="desc" defaultValue={item?.desc || ""} rows={2} maxLength={500} disabled={isDisabled} /></Field>
      {error ? <p role="alert" className="sys-admin-error">{error}</p> : null}
      <footer>
        <button type="button" className="sys-admin-button" disabled={busy} onClick={close}>{isDisabled ? "关闭" : "取消"}</button>
        {isDisabled ? null : <button className="sys-admin-button is-primary" disabled={busy}>保存模板</button>}
      </footer>
    </form>
  </Modal>;
}

const BUILTIN_STEPS = [
  { value: "addGroup", label: "addGroup（创建用户组）", kind: "group" },
  { value: "delGroup", label: "delGroup（删除用户组）", kind: "group" },
  { value: "addUser", label: "addUser（创建系统用户）", kind: "user" },
  { value: "delUser", label: "delUser（删除系统用户）", kind: "user" },
  { value: "updateUser", label: "updateUser（更新用户/密码）", kind: "user" },
  { value: "copyFile", label: "copyFile（复制文件）", kind: "file" },
  { value: "deleteFile", label: "deleteFile（删除文件）", kind: "file" },
  { value: "sedProfile", label: "sedProfile（配置文本替换）", kind: "file" },
  { value: "uncompress", label: "uncompress（安全解压归档）", kind: "file" },
  { value: "updatePermissions", label: "updatePermissions（修改权限/属主）", kind: "file" },
];

function VersionedModelModal({ parentModel, templates = [], environment, close, saved }) {
  const usableTemplates = templates.filter(t => !t.disabled && t.status !== "已停用");
  const [stepMode, setStepMode] = useState("sqlTool");
  const [sqlSource, setSqlSource] = useState("sqlContent");
  const [builtinType, setBuiltinType] = useState("addGroup");
  const [apiExecMachine, setApiExecMachine] = useState("local");
  const [selectedTemplateID, setSelectedTemplateID] = useState(usableTemplates[0]?.id || "");
  const [vars, setVars] = useState([{ key: "", defaultVal: "" }]);
  const [replaces, setReplaces] = useState([{ key: "", value: "" }]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const isNewVersion = Boolean(parentModel?.amId);

  async function submit(event) {
    event.preventDefault();
    const values = new FormData(event.currentTarget);
    const declaredVars = vars
      .map(item => ({ key: item.key.trim(), defaultVal: item.defaultVal.trim() }))
      .filter(item => item.key !== "" || item.defaultVal !== "");

    let steps;
    if (stepMode === "sqlTool") {
      const step = {
        stepName: values.get("stepName").trim() || "apply-sql",
        stepType: "sqlTool",
        connectionUrl: values.get("connectionUrl").trim(),
        username: values.get("username").trim(),
        password: values.get("password"),
      };
      if (sqlSource === "sqlFile") {
        step.sqlFile = values.get("sqlFile").trim();
        step.sqlVersion = values.get("sqlVersion").trim();
        step.forceExecute = values.get("forceExecute") === "on";
      } else if (sqlSource === "kittingFile") {
        step.kittingFile = values.get("kittingFile").trim();
        step.sqlVersion = values.get("sqlVersion").trim();
        step.forceExecute = values.get("forceExecute") === "on";
      } else {
        step.sqlContent = values.get("sqlContent");
      }
      const cleanReplaces = replaces
        .map(item => ({ key: item.key.trim(), value: item.value }))
        .filter(item => item.key !== "");
      if (cleanReplaces.length > 0) step.replace = cleanReplaces;
      steps = [step];
    } else if (stepMode === "script") {
      steps = [{
        stepName: values.get("stepName").trim() || "run-script",
        stepType: "script",
        execUser: values.get("execUser").trim() || "root",
        script: values.get("script"),
      }];
    } else if (stepMode === "builtin") {
      const step = {
        stepName: values.get("stepName").trim() || builtinType,
        stepType: builtinType,
        execUser: values.get("execUser")?.trim() || "root",
      };
      if (builtinType === "addGroup" || builtinType === "delGroup") {
        step.groupName = values.get("groupName").trim();
        if (values.get("gid")?.trim()) step.gid = values.get("gid").trim();
      } else if (builtinType === "addUser" || builtinType === "delUser" || builtinType === "updateUser") {
        step.userName = values.get("userName").trim();
        if (values.get("userPassword")) step.password = values.get("userPassword");
        if (values.get("groupName")?.trim()) step.groupName = values.get("groupName").trim();
      } else {
        const fp = { filePath: values.get("filePath").trim() };
        if (values.get("destPath")?.trim()) fp.destPath = values.get("destPath").trim();
        if (values.get("oldStr")?.trim()) fp.oldStr = values.get("oldStr");
        if (values.get("newStr") != null && values.get("newStr") !== "") fp.newStr = values.get("newStr");
        if (values.get("mode")?.trim()) fp.mode = values.get("mode").trim();
        if (values.get("owner")?.trim()) fp.owner = values.get("owner").trim();
        step.fileParams = [fp];
      }
      steps = [step];
    } else if (stepMode === "sendAPI") {
      steps = [{
        stepName: values.get("stepName").trim() || "call-api",
        stepType: "sendAPI",
        execMachine: apiExecMachine,
        apiUrl: values.get("apiUrl").trim(),
        apiType: values.get("apiType") || "GET",
        successCode: values.get("successCode").trim() || "200",
        outParam: values.get("outParam").trim() || "apiResp",
        body: values.get("apiBody") || "",
      }];
    } else if (stepMode === "template") {
      const chosen = usableTemplates.find(t => t.id === selectedTemplateID);
      if (!chosen) {
        setError("请先在「组件模板库」创建至少一个可用的通用组件模板。");
        return;
      }
      try {
        const parsed = JSON.parse(chosen.content);
        const list = Array.isArray(parsed) ? parsed : [parsed];
        steps = list.map((it, i) => ({ stepName: it.stepName || (chosen.name + "-" + (i + 1)), ...it }));
      } catch (parseErr) {
        setError("所选组件模板内容不是合法 JSON 步骤：" + parseErr.message);
        return;
      }
    } else {
      try {
        const parsed = JSON.parse(values.get("rawSteps"));
        if (!Array.isArray(parsed) || parsed.length === 0) throw new Error("步骤 JSON 须为非空数组");
        steps = parsed;
      } catch (parseErr) {
        setError("步骤 JSON 格式错误：" + parseErr.message);
        return;
      }
    }

    const payload = {
      amName: values.get("amName").trim(),
      amVersion: values.get("amVersion").trim(),
      amType: values.get("amType") || "app",
      descInfo: values.get("descInfo").trim(),
      declaredVars,
      steps,
    };
    if (isNewVersion) payload.amId = parentModel.amId;

    setBusy(true);
    setError("");
    try {
      await legacyRequest("/liveops/opsAppDeploy/api/appModelVersion/save", {
        method: "POST",
        environment,
        body: payload,
      });
      saved();
    } catch (failure) {
      setError(failure.message);
      setBusy(false);
    }
  }

  return <Modal className="sys-admin-modal" title={isNewVersion ? "新增模型版本 · " + parentModel.amName : "新建版本化应用模型"} close={() => { if (!busy) close(); }}>
    <form className="sys-admin-form" onSubmit={submit}>
      <Field label="模型名称"><input name="amName" defaultValue={parentModel?.amName || ""} maxLength={64} required autoFocus={!isNewVersion} /></Field>
      <Field label="版本号"><input name="amVersion" placeholder="例如 1.0.0" maxLength={64} required autoFocus={isNewVersion} /></Field>
      <Field label="模型类型">
        <select name="amType" defaultValue={parentModel?.amType || "app"}>
          <option value="app">应用模板 (app)</option>
          <option value="cluster">组合集群 (cluster)</option>
          <option value="component">组件模板 (component)</option>
          <option value="infra">基础设施 (infra)</option>
        </select>
      </Field>
      <Field label="版本说明"><input name="descInfo" maxLength={256} placeholder="例如 初始化订单库表结构" /></Field>

      <Field label="步骤编排模式">
        <select value={stepMode} onChange={event => setStepMode(event.target.value)}>
          <option value="sqlTool">sqlTool（兼容 PostgreSQL 协议的数据库变更，支持对象存储 SigV4 与 SHA-256 幂等）</option>
          <option value="script">script（Salt 3008.6 / Go Agent 脚本步骤）</option>
          <option value="builtin">内置 10 类主机运维步骤（用户组 / 文件复制替换解压权限）</option>
          <option value="sendAPI">sendAPI（支持平台侧 local 或目标主机侧 remote 调用）</option>
          <option value="template">从已保存组件模板一键引入</option>
          <option value="json">自定义步骤 JSON 数组</option>
        </select>
      </Field>

      {stepMode === "sqlTool" ? <>
        <Field label="步骤名称"><input name="stepName" defaultValue="apply-sql" maxLength={64} required /></Field>
        <Field label="JDBC 连接串"><input name="connectionUrl" placeholder="jdbc:postgresql://192.168.x.x:5432/hiops?currentSchema=public" required /></Field>
        <Field label="数据库账号"><input name="username" placeholder="postgres" required /></Field>
        <Field label="数据库密码"><input name="password" type="password" autoComplete="new-password" placeholder="支持明文或 AESGCM 密文" required /></Field>
        <Field label="SQL 来源">
          <select value={sqlSource} onChange={event => setSqlSource(event.target.value)}>
            <option value="sqlContent">内联 SQL 文本（不记版本号）</option>
            <option value="sqlFile">对象存储或齐套目录 SQL 文件（启用 hiops_sql_versions 幂等）</option>
            <option value="kittingFile">齐套 SQL 文件路径 kittingFile（启用幂等）</option>
          </select>
        </Field>
        {sqlSource === "sqlFile" ? <>
          <Field label="SQL 文件路径"><input name="sqlFile" placeholder="s3://sql-bucket/migrations/init_v1.sql" maxLength={512} required /></Field>
          <Field label="SQL 版本号"><input name="sqlVersion" placeholder="v1.0.0" maxLength={64} required /></Field>
          <label className="check">
            <input type="checkbox" name="forceExecute" />
            <span>允许摘要变更时强制重跑（forceExecute）</span>
          </label>
        </> : sqlSource === "kittingFile" ? <>
          <Field label="齐套文件路径（kittingFile）"><input name="kittingFile" placeholder="kitting/sql/init_v1.sql" maxLength={512} required /></Field>
          <Field label="SQL 版本号"><input name="sqlVersion" placeholder="v1.0.0" maxLength={64} required /></Field>
          <label className="check">
            <input type="checkbox" name="forceExecute" />
            <span>允许摘要变更时强制重跑（forceExecute）</span>
          </label>
        </> : <Field label="SQL 文本">
          <textarea name="sqlContent" className="sys-admin-json" rows={4} spellCheck={false} placeholder="CREATE TABLE IF NOT EXISTS demo_t (id int PRIMARY KEY);" required />
        </Field>}
        <fieldset>
          <legend>占位符替换（可选）</legend>
          {replaces.map((rep, idx) => <div key={idx} className="sys-policy-inline">
            <input
              aria-label={"替换键 " + (idx + 1)}
              placeholder="${TABLE_NAME}"
              value={rep.key}
              onChange={e => setReplaces(prev => prev.map((it, i) => i === idx ? { ...it, key: e.target.value } : it))}
            />
            <input
              aria-label={"替换值 " + (idx + 1)}
              placeholder="orders_v1"
              value={rep.value}
              onChange={e => setReplaces(prev => prev.map((it, i) => i === idx ? { ...it, value: e.target.value } : it))}
            />
          </div>)}
          <button type="button" className="sys-admin-link" onClick={() => setReplaces(prev => [...prev, { key: "", value: "" }])}>+ 添加替换项</button>
        </fieldset>
      </> : stepMode === "script" ? <>
        <Field label="步骤名称"><input name="stepName" defaultValue="run-script" maxLength={64} required /></Field>
        <Field label="执行用户"><input name="execUser" defaultValue="root" maxLength={64} required /></Field>
        <Field label="脚本内容"><textarea name="script" className="sys-admin-json" rows={4} spellCheck={false} placeholder="#!/usr/bin/env bash&#10;echo ok" required /></Field>
      </> : stepMode === "builtin" ? <>
        <Field label="步骤名称"><input name="stepName" defaultValue={builtinType} maxLength={64} required /></Field>
        <Field label="内置步骤类型">
          <select value={builtinType} onChange={e => setBuiltinType(e.target.value)}>
            {BUILTIN_STEPS.map(s => <option key={s.value} value={s.value}>{s.label}</option>)}
          </select>
        </Field>
        <Field label="执行用户"><input name="execUser" defaultValue="root" maxLength={64} /></Field>
        {(builtinType === "addGroup" || builtinType === "delGroup") ? <>
          <Field label="用户组名（groupName）"><input name="groupName" placeholder="例如 appops" maxLength={32} required /></Field>
          {builtinType === "addGroup" ? <Field label="GID（可选）"><input name="gid" placeholder="例如 2001" maxLength={16} /></Field> : null}
        </> : (builtinType === "addUser" || builtinType === "delUser" || builtinType === "updateUser") ? <>
          <Field label="用户名（userName）"><input name="userName" placeholder="例如 appuser" maxLength={32} required /></Field>
          {builtinType !== "delUser" ? <Field label="用户口令（支持明文或 AESGCM 密文）"><input name="userPassword" type="password" autoComplete="new-password" required={builtinType === "addUser"} /></Field> : null}
          {builtinType !== "delUser" ? <Field label="所属组（可选）"><input name="groupName" placeholder="例如 appops" maxLength={32} /></Field> : null}
        </> : <>
          <Field label="源/目标文件路径（绝对路径）"><input name="filePath" placeholder="/opt/hiops/files/app.conf" maxLength={512} required /></Field>
          {(builtinType === "copyFile" || builtinType === "uncompress") ? <Field label="目标路径 / 解压目录"><input name="destPath" placeholder="/opt/app/release/" maxLength={512} required /></Field> : null}
          {builtinType === "sedProfile" ? <>
            <Field label="待替换内容（oldStr）"><input name="oldStr" placeholder="DEBUG=true" required /></Field>
            <Field label="替换为（newStr）"><input name="newStr" placeholder="DEBUG=false" /></Field>
          </> : null}
          {builtinType === "updatePermissions" ? <>
            <Field label="八进制权限（mode，如 0640）"><input name="mode" placeholder="0640" maxLength={8} /></Field>
            <Field label="属主（owner，如 appuser:appops）"><input name="owner" placeholder="appuser:appops" maxLength={64} /></Field>
          </> : null}
        </>}
      </> : stepMode === "sendAPI" ? <>
        <Field label="步骤名称"><input name="stepName" defaultValue="call-api" maxLength={64} required /></Field>
        <Field label="执行侧（execMachine）">
          <select value={apiExecMachine} onChange={e => setApiExecMachine(e.target.value)}>
            <option value="local">平台侧发起（local，受出站 SSRF 校验）</option>
            <option value="remote">目标主机侧发起（remote，经受控 Agent/Salt 执行）</option>
          </select>
        </Field>
        <Field label="接口地址（apiUrl）"><input name="apiUrl" placeholder="http://127.0.0.1:8080/healthz" maxLength={2048} required /></Field>
        <Field label="HTTP 方法">
          <select name="apiType" defaultValue="GET">
            <option value="GET">GET</option>
            <option value="POST">POST</option>
            <option value="PUT">PUT</option>
            <option value="DELETE">DELETE</option>
          </select>
        </Field>
        <Field label="期望状态码"><input name="successCode" defaultValue="200" maxLength={16} required /></Field>
        <Field label="输出变量名（outParam）"><input name="outParam" defaultValue="apiResp" maxLength={64} required /></Field>
        <Field label="请求体（可选 JSON）"><textarea name="apiBody" className="sys-admin-json" rows={3} spellCheck={false} /></Field>
      </> : stepMode === "template" ? <>
        <Field label="选择已有组件模板">
          <select value={selectedTemplateID} onChange={e => setSelectedTemplateID(e.target.value)} required>
            {usableTemplates.length === 0 ? <option value="">暂无可用组件模板</option> :
              usableTemplates.map(t => <option key={t.id} value={t.id}>{t.name}（{t.code} · {t.type}）</option>)}
          </select>
        </Field>
      </> : <Field label="步骤 JSON 数组">
        <textarea name="rawSteps" className="sys-admin-json" rows={6} spellCheck={false} defaultValue={'[\n  {\n    "stepName": "apply-sql",\n    "stepType": "sqlTool",\n    "connectionUrl": "jdbc:postgresql://127.0.0.1:5432/demo",\n    "username": "postgres",\n    "password": "",\n    "sqlContent": "SELECT 1;"\n  }\n]'} required />
      </Field>}

      <fieldset>
        <legend>声明变量 declaredVars（可选）</legend>
        {vars.map((v, idx) => <div key={idx} className="sys-policy-inline">
          <input
            aria-label={"变量名 " + (idx + 1)}
            placeholder="变量名，如 TARGET_SCHEMA"
            value={v.key}
            onChange={e => setVars(prev => prev.map((it, i) => i === idx ? { ...it, key: e.target.value } : it))}
          />
          <input
            aria-label={"默认值 " + (idx + 1)}
            placeholder="默认值，如 public"
            value={v.defaultVal}
            onChange={e => setVars(prev => prev.map((it, i) => i === idx ? { ...it, defaultVal: e.target.value } : it))}
          />
        </div>)}
        <button type="button" className="sys-admin-link" onClick={() => setVars(prev => [...prev, { key: "", defaultVal: "" }])}>+ 添加变量</button>
      </fieldset>

      {error ? <p role="alert" className="sys-admin-error">{error}</p> : null}
      <footer>
        <button type="button" className="sys-admin-button" disabled={busy} onClick={close}>取消</button>
        <button className="sys-admin-button is-primary" disabled={busy}>保存版本</button>
      </footer>
    </form>
  </Modal>;
}

function ModelVersionsModal({ model, environment, close, onChanged, onDeploy }) {
  const [state, setState] = useState({ loading: true, versions: [], error: "" });
  const [busyVer, setBusyVer] = useState("");

  useEffect(() => {
    const controller = new AbortController();
    legacyRequest("/liveops/opsAppDeploy/api/appModelVersion/queryVersion", {
      method: "POST",
      environment,
      body: { amId: model.amId },
      signal: controller.signal,
    })
      .then(res => setState({ loading: false, versions: Array.isArray(res.data) ? res.data : [], error: "" }))
      .catch(error => {
        if (error.name !== "AbortError") setState({ loading: false, versions: [], error: error.message });
      });
    return () => controller.abort();
  }, [model.amId, environment]);

  async function removeVersion(amVersion) {
    setBusyVer(amVersion);
    try {
      await legacyRequest("/liveops/opsAppDeploy/api/appModelVersion/delete", {
        method: "POST",
        environment,
        body: { amId: model.amId, amVersion },
      });
      setState(prev => ({ ...prev, versions: prev.versions.filter(v => v.amVersion !== amVersion) }));
      onChanged();
    } catch (failure) {
      setState(prev => ({ ...prev, error: failure.message }));
    } finally {
      setBusyVer("");
    }
  }

  return <Modal className="sys-admin-modal" title={"模型版本清单 · " + model.amName} close={close}>
    {state.error ? <p role="alert" className="sys-admin-error">{state.error}</p> : null}
    {state.loading ? <p role="status">正在读取版本详情…</p> :
      state.versions.length === 0 ? <p className="sys-admin-registry-note">暂无版本记录。</p> :
        <ul className="sys-policy-items">
          {state.versions.map(v => <li key={v.amVersion}>
            <span>
              <strong>{v.amVersion}</strong> · {Array.isArray(v.steps) ? v.steps.map(s => s.stepType).join(" → ") : "无步骤"}
              {" · 已部署 " + (v.deployNum || 0) + " 次"}
              {v.descInfo ? " · " + v.descInfo : ""}
            </span>
            <span className="sys-admin-actions">
              {onDeploy ? <button type="button" className="sys-admin-link" onClick={() => onDeploy({ kind: "model", target: model, version: v.amVersion, declaredVars: v.declaredVars || [] })}>
                部署此版本
              </button> : null}
              <button type="button" className="sys-admin-link" disabled={busyVer === v.amVersion} onClick={() => removeVersion(v.amVersion)}>
                删除版本
              </button>
            </span>
          </li>)}
        </ul>}
    <footer>
      <button type="button" className="sys-admin-button" onClick={close}>关闭</button>
    </footer>
  </Modal>;
}

function GroupVersionsModal({ group, environment, close, onChanged, onDeploy }) {
  const groupID = group.groupId || group.id;
  const [state, setState] = useState({ loading: true, versions: [], error: "" });
  const [busyVer, setBusyVer] = useState("");

  useEffect(() => {
    const controller = new AbortController();
    legacyRequest("/liveops/opsAppDeploy/api/appModelGroupVersion/queryVersion", {
      method: "POST",
      environment,
      body: { groupId: groupID },
      signal: controller.signal,
    })
      .then(res => setState({ loading: false, versions: Array.isArray(res.data) ? res.data : [], error: "" }))
      .catch(error => {
        if (error.name !== "AbortError") setState({ loading: false, versions: [], error: error.message });
      });
    return () => controller.abort();
  }, [groupID, environment]);

  async function removeVersion(groupVersion) {
    setBusyVer(groupVersion);
    try {
      await legacyRequest("/liveops/opsAppDeploy/api/appModelGroupVersion/delete", {
        method: "POST",
        environment,
        body: { groupId: groupID, groupVersion },
      });
      setState(prev => ({ ...prev, versions: prev.versions.filter(v => v.groupVersion !== groupVersion) }));
      onChanged();
    } catch (failure) {
      setState(prev => ({ ...prev, error: failure.message }));
    } finally {
      setBusyVer("");
    }
  }

  return <Modal className="sys-admin-modal" title={"运行组版本清单 · " + group.groupName} close={close}>
    {state.error ? <p role="alert" className="sys-admin-error">{state.error}</p> : null}
    {state.loading ? <p role="status">正在读取运行组版本…</p> :
      state.versions.length === 0 ? <p className="sys-admin-registry-note">暂无运行组版本记录。</p> :
        <ul className="sys-policy-items">
          {state.versions.map(v => <li key={v.groupVersion}>
            <span>
              <strong>{v.groupVersion}</strong> · {Array.isArray(v.amMembers) ? v.amMembers.map(m => (m.aliaName || m.amId) + "@" + (m.amVersion || "latest")).join(" → ") : "无成员"}
              {" · 已部署 " + (v.deployNum || 0) + " 次"}
              {v.descInfo ? " · " + v.descInfo : ""}
            </span>
            <span className="sys-admin-actions">
              {onDeploy ? <button type="button" className="sys-admin-link" onClick={() => onDeploy({ kind: "group", target: group, version: v.groupVersion, declaredVars: [] })}>
                部署此版本
              </button> : null}
              <button type="button" className="sys-admin-link" disabled={busyVer === v.groupVersion} onClick={() => removeVersion(v.groupVersion)}>
                删除版本
              </button>
            </span>
          </li>)}
        </ul>}
    <footer>
      <button type="button" className="sys-admin-button" onClick={close}>关闭</button>
    </footer>
  </Modal>;
}

function DeployVersionModal({ request, environment, close, onDeployed }) {
  const isGroup = request.kind === "group";
  const targetName = isGroup ? request.target.groupName : request.target.amName;
  const initVars = (Array.isArray(request.declaredVars) ? request.declaredVars : [])
    .map(v => ({ key: v.key || v.varName || "", value: v.defaultVal || v.defaultValue || "" }))
    .filter(v => v.key !== "");
  const [params, setParams] = useState(initVars.length > 0 ? initVars : [{ key: "", value: "" }]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function submit(event) {
    event.preventDefault();
    const values = new FormData(event.currentTarget);
    const inputParams = params
      .map(p => ({ key: p.key.trim(), value: p.value, type: "string" }))
      .filter(p => p.key !== "");

    setBusy(true);
    setError("");
    try {
      if (isGroup) {
        const res = await legacyRequest("/liveops/opsAppDeploy/api/appModelGroup/deploy", {
          method: "POST",
          environment,
          body: {
            groupId: request.target.groupId || request.target.id,
            groupVersion: request.version,
            jobName: values.get("jobName").trim(),
            timeout: String(values.get("timeout").trim() || "600"),
            inputParams,
          },
        });
        onDeployed("运行组部署已提交（版本 " + request.version + "，任务ID：" + (res?.data?.id || "已生成") + "）");
      } else {
        const res = await legacyRequest("/liveops/opsAppDeploy/api/deploy/deployApp", {
          method: "POST",
          environment,
          body: {
            amId: request.target.amId,
            amVersion: request.version,
            jobName: values.get("jobName").trim(),
            regions: values.get("regions").trim() || "global",
            timeOut: String(values.get("timeout").trim() || "600"),
            inputParams,
          },
        });
        onDeployed("模型部署已提交（版本 " + request.version + "，作业ID：" + (res?.jobId || res?.data?.jobId || "已生成") + "）");
      }
    } catch (failure) {
      setError(failure.message);
      setBusy(false);
    }
  }

  return <Modal className="sys-admin-modal" title={(isGroup ? "一键部署运行组 · " : "一键部署版本模型 · ") + targetName + "@" + request.version} close={() => { if (!busy) close(); }}>
    <form className="sys-admin-form" onSubmit={submit}>
      <Field label="部署作业名称（jobName）">
        <input name="jobName" defaultValue={targetName + "-" + request.version + "-" + Date.now().toString().slice(-4)} maxLength={64} required autoFocus />
      </Field>
      {!isGroup ? <Field label="配置中心标签（regions）"><input name="regions" defaultValue="global" maxLength={64} required /></Field> : null}
      <Field label="超时时间（秒）"><input name="timeout" type="number" min={10} max={604800} defaultValue={600} required /></Field>
      <fieldset>
        <legend>部署输入参数（自动预填 declaredVars 默认值）</legend>
        {params.map((p, idx) => <div key={idx} className="sys-policy-inline">
          <input
            aria-label={"参数名 " + (idx + 1)}
            placeholder="参数键名"
            value={p.key}
            onChange={e => setParams(prev => prev.map((it, i) => i === idx ? { ...it, key: e.target.value } : it))}
          />
          <input
            aria-label={"参数值 " + (idx + 1)}
            placeholder="参数值"
            value={p.value}
            onChange={e => setParams(prev => prev.map((it, i) => i === idx ? { ...it, value: e.target.value } : it))}
          />
        </div>)}
        <button type="button" className="sys-admin-link" onClick={() => setParams(prev => [...prev, { key: "", value: "" }])}>+ 添加参数</button>
      </fieldset>
      {error ? <p role="alert" className="sys-admin-error">{error}</p> : null}
      <footer>
        <button type="button" className="sys-admin-button" disabled={busy} onClick={close}>取消</button>
        <button className="sys-admin-button is-primary" disabled={busy}><Play size={14} aria-hidden="true" />立即部署</button>
      </footer>
    </form>
  </Modal>;
}

function VersionedGroupModal({ parentGroup, models, environment, close, saved }) {
  const isNewVersion = Boolean(parentGroup?.groupId || parentGroup?.id);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const firstModel = models[0];
  const [members, setMembers] = useState([{
    amId: firstModel?.amId || "",
    amVersion: firstModel?.latestVersion || "",
    aliaName: firstModel?.amName || "",
  }]);

  function addMember() {
    const m = models[0];
    setMembers(prev => [...prev, { amId: m?.amId || "", amVersion: m?.latestVersion || "", aliaName: "" }]);
  }

  function updateMember(idx, patch) {
    setMembers(prev => prev.map((item, i) => {
      if (i !== idx) return item;
      const next = { ...item, ...patch };
      if (patch.amId) {
        const chosen = models.find(m => m.amId === patch.amId);
        if (chosen) {
          next.amVersion = chosen.latestVersion || "";
          if (!next.aliaName) next.aliaName = chosen.amName;
        }
      }
      return next;
    }));
  }

  async function submit(event) {
    event.preventDefault();
    const values = new FormData(event.currentTarget);
    const cleanMembers = members
      .filter(m => m.amId)
      .map((m, idx) => {
        const chosen = models.find(item => item.amId === m.amId);
        return {
          aliaName: m.aliaName.trim() || chosen?.amName || ("member-" + (idx + 1)),
          amId: m.amId,
          amVersion: m.amVersion.trim() || chosen?.latestVersion || "",
        };
      });
    if (cleanMembers.length === 0) {
      setError("请至少选择一个版本化应用模型作为运行组成员。");
      return;
    }
    const payload = {
      groupName: values.get("groupName").trim(),
      groupVersion: values.get("groupVersion").trim(),
      descInfo: values.get("descInfo").trim(),
      amMembers: cleanMembers,
    };
    if (isNewVersion) payload.groupId = parentGroup.groupId || parentGroup.id;

    setBusy(true);
    setError("");
    try {
      await legacyRequest("/liveops/opsAppDeploy/api/appModelGroupVersion/save", {
        method: "POST",
        environment,
        body: payload,
      });
      saved();
    } catch (failure) {
      setError(failure.message);
      setBusy(false);
    }
  }

  return <Modal className="sys-admin-modal" title={isNewVersion ? "新增运行组版本 · " + parentGroup.groupName : "新建版本化运行组"} close={() => { if (!busy) close(); }}>
    <form className="sys-admin-form" onSubmit={submit}>
      <Field label="运行组名称"><input name="groupName" defaultValue={parentGroup?.groupName || ""} maxLength={64} required autoFocus={!isNewVersion} /></Field>
      <Field label="运行组版本号"><input name="groupVersion" placeholder="例如 r1.0.0" maxLength={64} required autoFocus={isNewVersion} /></Field>
      <fieldset>
        <legend>多成员编排顺序（支持编排多个不同版本应用模型）</legend>
        {members.map((member, idx) => {
          const chosenModel = models.find(m => m.amId === member.amId);
          const availableVersions = Array.isArray(chosenModel?.versions) ? chosenModel.versions.map(v => v.amVersion) : [];
          return <div key={idx} style={{ borderBottom: "1px solid #e5e7eb", paddingBottom: 8, marginBottom: 8 }}>
            <Field label={"成员 " + (idx + 1) + " · 关联应用模型"}>
              <select value={member.amId} onChange={e => updateMember(idx, { amId: e.target.value })} required>
                {models.map(m => <option key={m.amId} value={m.amId}>{m.amName}（最新 {m.latestVersion || "—"}）</option>)}
              </select>
            </Field>
            <div className="sys-policy-inline">
              <select aria-label={"成员版本 " + (idx + 1)} value={member.amVersion} onChange={e => updateMember(idx, { amVersion: e.target.value })}>
                {availableVersions.map(ver => <option key={ver} value={ver}>{ver}</option>)}
              </select>
              <input
                aria-label={"成员别名 " + (idx + 1)}
                placeholder="成员别名，如 db-init"
                value={member.aliaName}
                maxLength={64}
                onChange={e => updateMember(idx, { aliaName: e.target.value })}
              />
              {members.length > 1 ? <button type="button" className="sys-admin-link" onClick={() => setMembers(prev => prev.filter((_, i) => i !== idx))}>移除</button> : null}
            </div>
          </div>;
        })}
        <button type="button" className="sys-admin-link" onClick={addMember}>+ 添加运行组成员</button>
      </fieldset>
      <Field label="说明"><input name="descInfo" maxLength={256} /></Field>
      {error ? <p role="alert" className="sys-admin-error">{error}</p> : null}
      <footer>
        <button type="button" className="sys-admin-button" disabled={busy} onClick={close}>取消</button>
        <button className="sys-admin-button is-primary" disabled={busy}>保存运行组</button>
      </footer>
    </form>
  </Modal>;
}

export function ComponentTemplatesWorkbench() {
  const [envState, setEnv] = useSelectableEnvironments();
  const [tab, setTab] = useState("templates");
  const [keyword, setKeyword] = useState("");
  const [refreshTick, setRefreshTick] = useState(0);
  const [templates, setTemplates] = useState({ loading: false, items: [], total: 0, error: "" });
  const [models, setModels] = useState({ loading: false, items: [], total: 0, error: "" });
  const [groups, setGroups] = useState({ loading: false, items: [], total: 0, error: "" });
  const [editingTemplate, setEditingTemplate] = useState(null);
  const [editingModel, setEditingModel] = useState(null);
  const [inspectingModel, setInspectingModel] = useState(null);
  const [editingGroup, setEditingGroup] = useState(null);
  const [inspectingGroup, setInspectingGroup] = useState(null);
  const [deploying, setDeploying] = useState(null);
  const [feedback, setFeedback] = useState({ message: "", error: "" });
  const modelImportRef = useRef(null);

  useEffect(() => {
    if (!envState.selected) return;
    const controller = new AbortController();
    if (tab === "templates") {
      setTemplates(prev => ({ ...prev, loading: true, error: "" }));
      legacyRequest("/liveops/opsAppDeploy/api/component/template/query", {
        method: "POST",
        environment: envState.selected,
        body: { keyword, pageNum: 1, pageSize: 50 },
        signal: controller.signal,
      })
        .then(res => setTemplates({ loading: false, items: Array.isArray(res.data) ? res.data : [], total: res.total || 0, error: "" }))
        .catch(error => {
          if (error.name !== "AbortError") setTemplates({ loading: false, items: [], total: 0, error: error.message });
        });
    } else if (tab === "models") {
      setModels(prev => ({ ...prev, loading: true, error: "" }));
      legacyRequest("/liveops/opsAppDeploy/api/appModel/version/query", {
        method: "POST",
        environment: envState.selected,
        body: { amName: keyword, pageNum: 1, pageSize: 50 },
        signal: controller.signal,
      })
        .then(res => setModels({ loading: false, items: Array.isArray(res.data) ? res.data : [], total: res.total || 0, error: "" }))
        .catch(error => {
          if (error.name !== "AbortError") setModels({ loading: false, items: [], total: 0, error: error.message });
        });
    } else {
      setGroups(prev => ({ ...prev, loading: true, error: "" }));
      Promise.all([
        legacyRequest("/liveops/opsAppDeploy/api/appModelGroup/version/query", {
          method: "POST",
          environment: envState.selected,
          body: { groupName: keyword, pageNum: 1, pageSize: 50 },
          signal: controller.signal,
        }),
        legacyRequest("/liveops/opsAppDeploy/api/appModel/version/query", {
          method: "POST",
          environment: envState.selected,
          body: { pageNum: 1, pageSize: 100 },
          signal: controller.signal,
        }),
      ])
        .then(([gRes, mRes]) => {
          setGroups({ loading: false, items: Array.isArray(gRes.data) ? gRes.data : [], total: gRes.total || 0, error: "" });
          setModels(prev => ({ ...prev, items: Array.isArray(mRes.data) ? mRes.data : [], total: mRes.total || 0 }));
        })
        .catch(error => {
          if (error.name !== "AbortError") setGroups({ loading: false, items: [], total: 0, error: error.message });
        });
    }
    return () => controller.abort();
  }, [envState.selected, tab, keyword, refreshTick]);

  async function removeTemplate(item) {
    setFeedback({ message: "", error: "" });
    try {
      await legacyRequest("/liveops/opsAppDeploy/api/component/template/delete/" + encodeURIComponent(item.id), {
        method: "DELETE",
        environment: envState.selected,
      });
      setFeedback({ message: "已删除组件模板 " + item.name, error: "" });
      setRefreshTick(n => n + 1);
    } catch (failure) {
      setFeedback({ message: "", error: failure.message });
    }
  }

  async function removeModel(item) {
    setFeedback({ message: "", error: "" });
    try {
      await legacyRequest("/liveops/opsAppDeploy/api/appModel/version/delete", {
        method: "POST",
        environment: envState.selected,
        body: { amId: item.amId },
      });
      setFeedback({ message: "已删除版本化应用模型 " + item.amName, error: "" });
      setRefreshTick(n => n + 1);
    } catch (failure) {
      setFeedback({ message: "", error: failure.message });
    }
  }

  async function removeGroup(item) {
    setFeedback({ message: "", error: "" });
    try {
      await legacyRequest("/liveops/opsAppDeploy/api/appModelGroup/version/delete", {
        method: "POST",
        environment: envState.selected,
        body: { groupId: item.groupId || item.id },
      });
      setFeedback({ message: "已删除版本化运行组 " + item.groupName, error: "" });
      setRefreshTick(n => n + 1);
    } catch (failure) {
      setFeedback({ message: "", error: failure.message });
    }
  }

  function exportModelJSON(item) {
    const blob = new Blob([JSON.stringify(item, null, 2)], { type: "application/json;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = (item.amName || "model") + "-" + (item.latestVersion || "v1") + ".json";
    a.click();
    URL.revokeObjectURL(url);
  }

  async function importModelJSON(event) {
    const file = event.target.files?.[0];
    event.target.value = "";
    if (!file || !envState.selected) return;
    setFeedback({ message: "", error: "" });
    try {
      const parsed = JSON.parse(await file.text());
      const latestVer = Array.isArray(parsed.versions) && parsed.versions.length > 0
        ? parsed.versions[parsed.versions.length - 1]
        : parsed;
      await legacyRequest("/liveops/opsAppDeploy/api/appModelVersion/save", {
        method: "POST",
        environment: envState.selected,
        body: {
          amName: parsed.amName || latestVer.amName || file.name.replace(/\.json$/i, ""),
          amVersion: latestVer.amVersion || parsed.latestVersion || "v1.0.0",
          amType: parsed.amType || latestVer.amType || "app",
          descInfo: latestVer.descInfo || parsed.descInfo || "JSON 导入",
          declaredVars: latestVer.declaredVars || parsed.declaredVars || [],
          steps: latestVer.steps || parsed.steps || [],
        },
      });
      setFeedback({ message: "已从 JSON 导入版本化模型。", error: "" });
      setRefreshTick(n => n + 1);
    } catch (failure) {
      setFeedback({ message: "", error: "JSON 导入失败：" + failure.message });
    }
  }

  return <section className="sys-admin-panel">
    <div className="sys-admin-toolbar">
      <EnvironmentSelector environments={envState.environments} value={envState.selected} onChange={setEnv} />
      <input
        type="search"
        className="sys-admin-search"
        value={keyword}
        onChange={event => setKeyword(event.target.value)}
        placeholder={tab === "templates" ? "按编码、名称或分组筛选" : tab === "models" ? "按模型名称筛选" : "按运行组名称筛选"}
        aria-label="筛选条件"
      />
      <button type="button" className="sys-admin-button" onClick={() => setRefreshTick(n => n + 1)}>
        <RefreshCw size={15} aria-hidden="true" />刷新
      </button>
      {tab === "templates" && envState.selected ? <button type="button" className="sys-admin-button is-primary" onClick={() => setEditingTemplate({})}>
        <Plus size={15} aria-hidden="true" />新建组件模板
      </button> : null}
      {tab === "models" && envState.selected ? <>
        <input ref={modelImportRef} type="file" accept=".json,application/json" style={{ display: "none" }} onChange={importModelJSON} />
        <button type="button" className="sys-admin-button" onClick={() => modelImportRef.current?.click()}>
          <Upload size={15} aria-hidden="true" />导入 JSON
        </button>
        <button type="button" className="sys-admin-button is-primary" onClick={() => setEditingModel({})}>
          <Plus size={15} aria-hidden="true" />新建版本化模型
        </button>
      </> : null}
      {tab === "groups" && envState.selected ? <button type="button" className="sys-admin-button is-primary" onClick={() => setEditingGroup({})}>
        <Plus size={15} aria-hidden="true" />新建版本化运行组
      </button> : null}
    </div>

    <div className="sys-admin-permission-nav" role="tablist" aria-label="组件与版本视图">
      <button type="button" role="tab" aria-selected={tab === "templates"} className={tab === "templates" ? "sys-admin-button is-primary" : "sys-admin-button"} onClick={() => setTab("templates")}>
        组件模板库（{templates.total}）
      </button>
      <button type="button" role="tab" aria-selected={tab === "models"} className={tab === "models" ? "sys-admin-button is-primary" : "sys-admin-button"} onClick={() => setTab("models")}>
        版本化应用模型（{models.total}）
      </button>
      <button type="button" role="tab" aria-selected={tab === "groups"} className={tab === "groups" ? "sys-admin-button is-primary" : "sys-admin-button"} onClick={() => setTab("groups")}>
        版本化运行组（{groups.total}）
      </button>
    </div>

    {envState.error ? <p role="alert" className="sys-admin-error">{envState.error}</p> : null}
    {feedback.error ? <p role="alert" className="sys-admin-error">{feedback.error}</p> : null}
    {feedback.message ? <p role="status" className="sys-admin-registry-note">{feedback.message}</p> : null}

    {tab === "templates" ? <>
      {templates.error ? <p role="alert" className="sys-admin-error">{templates.error}</p> : null}
      <div className="sys-admin-table-wrap">
        <table className="sys-admin-table">
          <thead>
            <tr>
              <th>名称与编码</th>
              <th className="sys-admin-wide-cell">类型 / 格式</th>
              <th className="sys-admin-wide-cell">分组</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {templates.loading ? <tr><td colSpan={4} className="sys-admin-empty">正在读取组件模板…</td></tr> :
              templates.items.length === 0 ? <tr><td colSpan={4} className="sys-admin-empty">当前环境暂无组件模板，点击「新建组件模板」即可创建。</td></tr> :
                templates.items.map(item => {
                  const disabled = Boolean(item.disabled || item.status === "已停用");
                  return <tr key={item.id}>
                    <td>
                      <strong>{item.name}</strong>{disabled ? " · 已停用" : ""}
                      <div className="sys-admin-compact-detail">{item.code} · {item.type}/{item.contentType}{disabled ? " · 已停用" : ""}</div>
                    </td>
                    <td className="sys-admin-wide-cell">{item.type} / {item.contentType}{disabled ? "（已停用）" : ""}</td>
                    <td className="sys-admin-wide-cell">{item.group || "—"}</td>
                    <td className="sys-admin-actions">
                      <button type="button" className="sys-admin-link" onClick={() => setEditingTemplate(item)}>{disabled ? "查看" : "编辑"}</button>
                      <button type="button" className="sys-admin-link" onClick={() => removeTemplate(item)}>删除</button>
                    </td>
                  </tr>;
                })}
          </tbody>
        </table>
      </div>
    </> : tab === "models" ? <>
      {models.error ? <p role="alert" className="sys-admin-error">{models.error}</p> : null}
      <div className="sys-admin-table-wrap">
        <table className="sys-admin-table">
          <thead>
            <tr>
              <th>模型名称</th>
              <th className="sys-admin-wide-cell">最新版本 / 版本数</th>
              <th className="sys-admin-wide-cell">更新时间</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {models.loading ? <tr><td colSpan={4} className="sys-admin-empty">正在读取版本化应用模型…</td></tr> :
              models.items.length === 0 ? <tr><td colSpan={4} className="sys-admin-empty">当前环境暂无版本化应用模型，点击「新建版本化模型」即可编排 sqlTool 或脚本步骤。</td></tr> :
                models.items.map(item => <tr key={item.amId}>
                  <td>
                    <strong>{item.amName}</strong>
                    <div className="sys-admin-compact-detail">最新：{item.latestVersion || "—"}（{Array.isArray(item.versions) ? item.versions.length : 0} 个版本）</div>
                  </td>
                  <td className="sys-admin-wide-cell">{item.latestVersion || "—"}（{Array.isArray(item.versions) ? item.versions.length : 0} 版）</td>
                  <td className="sys-admin-wide-cell">{item.lasteUpadteDate || item.createDate || "—"}</td>
                  <td className="sys-admin-actions">
                    <button type="button" className="sys-admin-link" onClick={() => {
                      const versions = Array.isArray(item.versions) ? item.versions : [];
                      const latestObj = versions.find(v => v.amVersion === item.latestVersion) || versions[versions.length - 1];
                      setDeploying({ kind: "model", target: item, version: item.latestVersion || latestObj?.amVersion || "v1", declaredVars: latestObj?.declaredVars || [] });
                    }}>部署</button>
                    <button type="button" className="sys-admin-link" onClick={() => setEditingModel(item)}>新增版本</button>
                    <button type="button" className="sys-admin-link" onClick={() => setInspectingModel(item)}>查看版本</button>
                    <button type="button" className="sys-admin-link" onClick={() => exportModelJSON(item)}>导出 JSON</button>
                    <button type="button" className="sys-admin-link" onClick={() => removeModel(item)}>删除</button>
                  </td>
                </tr>)}
          </tbody>
        </table>
      </div>
    </> : <>
      {groups.error ? <p role="alert" className="sys-admin-error">{groups.error}</p> : null}
      <div className="sys-admin-table-wrap">
        <table className="sys-admin-table">
          <thead>
            <tr>
              <th>运行组名称</th>
              <th className="sys-admin-wide-cell">最新版本 / 版本数</th>
              <th className="sys-admin-wide-cell">更新时间</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {groups.loading ? <tr><td colSpan={4} className="sys-admin-empty">正在读取版本化运行组…</td></tr> :
              groups.items.length === 0 ? <tr><td colSpan={4} className="sys-admin-empty">当前环境暂无版本化运行组，点击「新建版本化运行组」即可编排。</td></tr> :
                groups.items.map(item => <tr key={item.groupId || item.id}>
                  <td>
                    <strong>{item.groupName}</strong>
                    <div className="sys-admin-compact-detail">最新：{item.latestVersion || "—"}（{Array.isArray(item.versions) ? item.versions.length : 0} 个版本）</div>
                  </td>
                  <td className="sys-admin-wide-cell">{item.latestVersion || "—"}（{Array.isArray(item.versions) ? item.versions.length : 0} 版）</td>
                  <td className="sys-admin-wide-cell">{item.lasteUpadteDate || item.createDate || "—"}</td>
                  <td className="sys-admin-actions">
                    <button type="button" className="sys-admin-link" onClick={() => setDeploying({ kind: "group", target: item, version: item.latestVersion || "", declaredVars: [] })}>部署</button>
                    <button type="button" className="sys-admin-link" onClick={() => setEditingGroup(item)}>新增版本</button>
                    <button type="button" className="sys-admin-link" onClick={() => setInspectingGroup(item)}>查看版本</button>
                    <button type="button" className="sys-admin-link" onClick={() => removeGroup(item)}>删除</button>
                  </td>
                </tr>)}
          </tbody>
        </table>
      </div>
    </>}

    {editingTemplate ? <ComponentTemplateModal
      item={editingTemplate}
      environment={envState.selected}
      close={() => setEditingTemplate(null)}
      saved={() => {
        setEditingTemplate(null);
        setFeedback({ message: "组件模板已保存。", error: "" });
        setRefreshTick(n => n + 1);
      }}
    /> : null}

    {editingModel ? <VersionedModelModal
      parentModel={editingModel}
      templates={templates.items}
      environment={envState.selected}
      close={() => setEditingModel(null)}
      saved={() => {
        setEditingModel(null);
        setFeedback({ message: "版本化应用模型已保存（已自动桥接至部署引擎）。", error: "" });
        setRefreshTick(n => n + 1);
      }}
    /> : null}

    {inspectingModel ? <ModelVersionsModal
      model={inspectingModel}
      environment={envState.selected}
      close={() => setInspectingModel(null)}
      onChanged={() => setRefreshTick(n => n + 1)}
      onDeploy={req => {
        setInspectingModel(null);
        setDeploying(req);
      }}
    /> : null}

    {editingGroup ? <VersionedGroupModal
      parentGroup={editingGroup}
      models={models.items}
      environment={envState.selected}
      close={() => setEditingGroup(null)}
      saved={() => {
        setEditingGroup(null);
        setFeedback({ message: "版本化运行组已保存。", error: "" });
        setRefreshTick(n => n + 1);
      }}
    /> : null}

    {inspectingGroup ? <GroupVersionsModal
      group={inspectingGroup}
      environment={envState.selected}
      close={() => setInspectingGroup(null)}
      onChanged={() => setRefreshTick(n => n + 1)}
      onDeploy={req => {
        setInspectingGroup(null);
        setDeploying(req);
      }}
    /> : null}

    {deploying ? <DeployVersionModal
      request={deploying}
      environment={envState.selected}
      close={() => setDeploying(null)}
      onDeployed={msg => {
        setDeploying(null);
        setFeedback({ message: msg, error: "" });
        setRefreshTick(n => n + 1);
      }}
    /> : null}
  </section>;
}

function ActiveSpecPreviewModal({ templateMatch, environment, close }) {
  const [state, setState] = useState({ loading: true, params: [], error: "" });

  useEffect(() => {
    const controller = new AbortController();
    legacyRequest("/liveops/model/api/deploy/service/specification/view?templateMatch=" + encodeURIComponent(templateMatch), {
      method: "GET",
      environment,
      signal: controller.signal,
    })
      .then(res => setState({ loading: false, params: Array.isArray(res.data) ? res.data : [], error: "" }))
      .catch(error => {
        if (error.name !== "AbortError") setState({ loading: false, params: [], error: error.message });
      });
    return () => controller.abort();
  }, [templateMatch, environment]);

  return <Modal className="sys-admin-modal" title={"当前生效规格参数 · " + templateMatch} close={close}>
    {state.error ? <p role="alert" className="sys-admin-error">{state.error}</p> : null}
    {state.loading ? <p role="status">正在读取生效规格参数…</p> :
      state.params.length === 0 ? <p className="sys-admin-registry-note">当前模板暂无生效规格参数。</p> :
        <ul className="sys-policy-items">
          {state.params.map((p, idx) => <li key={idx}>
            <span><strong>{p.specParameterName}</strong>（{p.serviceName} / {p.parameterName}）</span>
            <span>{p.specParameterValue}</span>
          </li>)}
        </ul>}
    <footer>
      <button type="button" className="sys-admin-button" onClick={close}>关闭</button>
    </footer>
  </Modal>;
}

export function SpecHistoryWorkbench() {
  const [envState, setEnv] = useSelectableEnvironments();
  const [tab, setTab] = useState("specs");
  const [templateFilter, setTemplateFilter] = useState("");
  const [refreshTick, setRefreshTick] = useState(0);
  const [specs, setSpecs] = useState({ loading: false, sums: [], rows: [], error: "" });
  const [history, setHistory] = useState({ loading: false, items: [], total: 0, error: "" });
  const [prevDiff, setPrevDiff] = useState({ loading: false, list: [], sums: [], error: "" });
  const [expansion, setExpansion] = useState({ loading: false, items: [], error: "" });
  const [saveAsTarget, setSaveAsTarget] = useState("");
  const [previewTarget, setPreviewTarget] = useState("");
  const [newSpecName, setNewSpecName] = useState("");
  const [feedback, setFeedback] = useState({ message: "", error: "" });
  const specFileRef = useRef(null);

  useEffect(() => {
    if (!envState.selected) return;
    const controller = new AbortController();
    const qs = templateFilter.trim() ? "?templateMatch=" + encodeURIComponent(templateFilter.trim()) : "";
    if (tab === "specs") {
      setSpecs(prev => ({ ...prev, loading: true, error: "" }));
      legacyRequest("/liveops/model/api/deploy/service/specification" + qs, {
        method: "GET",
        environment: envState.selected,
        signal: controller.signal,
      })
        .then(res => setSpecs({
          loading: false,
          sums: Array.isArray(res.data?.sum) ? res.data.sum : [],
          rows: Array.isArray(res.data?.list) ? res.data.list : [],
          error: "",
        }))
        .catch(error => {
          if (error.name !== "AbortError") setSpecs({ loading: false, sums: [], rows: [], error: error.message });
        });
    } else if (tab === "history") {
      setHistory(prev => ({ ...prev, loading: true, error: "" }));
      const hq = new URLSearchParams({ pageNum: "1", pageSize: "50" });
      if (templateFilter.trim()) hq.set("templateMatch", templateFilter.trim());
      legacyRequest("/liveops/model/api/deploy/specification/history?" + hq.toString(), {
        method: "GET",
        environment: envState.selected,
        signal: controller.signal,
      })
        .then(res => setHistory({
          loading: false,
          items: Array.isArray(res.data?.list) ? res.data.list : [],
          total: res.data?.total || 0,
          error: "",
        }))
        .catch(error => {
          if (error.name !== "AbortError") setHistory({ loading: false, items: [], total: 0, error: error.message });
        });
    } else if (tab === "prevDiff") {
      const mappingArg = templateFilter.trim() || specs.sums.map(s => s.templateMatch).filter(Boolean).slice(0, 10).join(",");
      if (!mappingArg) {
        setPrevDiff({ loading: false, list: [], sums: [], error: "" });
      } else {
        setPrevDiff(prev => ({ ...prev, loading: true, error: "" }));
        legacyRequest("/liveops/model/api/deploy/specification/history/mapping/prev?mapping=" + encodeURIComponent(mappingArg), {
          method: "GET",
          environment: envState.selected,
          signal: controller.signal,
        })
          .then(res => setPrevDiff({
            loading: false,
            list: Array.isArray(res.data?.list) ? res.data.list : [],
            sums: Array.isArray(res.data?.sum) ? res.data.sum : [],
            error: "",
          }))
          .catch(error => {
            if (error.name !== "AbortError") setPrevDiff({ loading: false, list: [], sums: [], error: error.message });
          });
      }
    } else {
      setExpansion(prev => ({ ...prev, loading: true, error: "" }));
      const eq = templateFilter.trim() ? "?nameStrs=" + encodeURIComponent(templateFilter.trim()) : "";
      legacyRequest("/liveops/model/api/deploy/expansion/iac/template/query" + eq, {
        method: "GET",
        environment: envState.selected,
        signal: controller.signal,
      })
        .then(res => setExpansion({
          loading: false,
          items: Array.isArray(res.data) ? res.data : [],
          error: "",
        }))
        .catch(error => {
          if (error.name !== "AbortError") setExpansion({ loading: false, items: [], error: error.message });
        });
    }
    return () => controller.abort();
  }, [envState.selected, tab, templateFilter, refreshTick]);

  async function switchSpec(templateMatch, specificationType) {
    setFeedback({ message: "", error: "" });
    try {
      await legacyRequest("/liveops/model/api/deploy/service/specification/change/specification", {
        method: "POST",
        environment: envState.selected,
        body: { templateMatch, specificationType },
      });
      setFeedback({ message: "已将 " + templateMatch + " 生效规格切换为 " + specificationType, error: "" });
      setRefreshTick(n => n + 1);
    } catch (failure) {
      setFeedback({ message: "", error: failure.message });
    }
  }

  async function deleteInactiveSpec(templateMatch, specificationType) {
    setFeedback({ message: "", error: "" });
    try {
      const dq = new URLSearchParams({ templateMatch, specificationType });
      await legacyRequest("/liveops/model/api/deploy/service/specification/delete/specification?" + dq.toString(), {
        method: "DELETE",
        environment: envState.selected,
      });
      setFeedback({ message: "已删除未生效规格「" + specificationType + "」", error: "" });
      setRefreshTick(n => n + 1);
    } catch (failure) {
      setFeedback({ message: "", error: failure.message });
    }
  }

  async function submitSaveAs(event) {
    event.preventDefault();
    if (!saveAsTarget || !newSpecName.trim()) return;
    setFeedback({ message: "", error: "" });
    try {
      await legacyRequest("/liveops/model/api/deploy/service/specification/saveas/specification", {
        method: "POST",
        environment: envState.selected,
        body: { templateMatch: saveAsTarget, specificationType: newSpecName.trim() },
      });
      setFeedback({ message: "已将 " + saveAsTarget + " 另存为规格 " + newSpecName.trim(), error: "" });
      setSaveAsTarget("");
      setNewSpecName("");
      setRefreshTick(n => n + 1);
    } catch (failure) {
      setFeedback({ message: "", error: failure.message });
    }
  }

  async function exportSpecExcel() {
    if (!envState.selected) return;
    setFeedback({ message: "", error: "" });
    try {
      const response = await fetch("/liveops/model/api/deploy/service/specification/export/all", {
        method: "GET",
        credentials: "same-origin",
        headers: { "X-LiveOps-Environment": envState.selected },
      });
      if (!response.ok) throw new Error("导出失败（HTTP " + response.status + "）");
      const ct = response.headers.get("Content-Type") || "";
      if (ct.includes("application/json")) {
        const errData = await response.json();
        throw new Error(errData.msg || errData.message || "导出失败");
      }
      const blob = await response.blob();
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = "serviceSpecification-v535.xlsx";
      a.click();
      URL.revokeObjectURL(url);
      setFeedback({ message: "已导出 12 列 535 服务规格 Excel。", error: "" });
    } catch (failure) {
      setFeedback({ message: "", error: failure.message });
    }
  }

  async function importSpecExcel(event) {
    const file = event.target.files?.[0];
    event.target.value = "";
    if (!file || !envState.selected) return;
    setFeedback({ message: "", error: "" });
    try {
      const fd = new FormData();
      fd.append("file", file);
      const response = await fetch("/liveops/model/api/deploy/service/specification/import/file", {
        method: "POST",
        credentials: "same-origin",
        headers: { "X-LiveOps-Environment": envState.selected },
        body: fd,
      });
      const data = await response.json().catch(() => ({}));
      if (!response.ok || (data.code && data.code !== "200")) {
        throw new Error(data.msg || data.message || "导入失败");
      }
      setFeedback({ message: data.data?.message || data.msg || "服务规格 Excel 导入成功（已记录 import 历史）。", error: "" });
      setRefreshTick(n => n + 1);
    } catch (failure) {
      setFeedback({ message: "", error: failure.message });
    }
  }

  return <section className="sys-admin-panel">
    <div className="sys-admin-toolbar">
      <EnvironmentSelector environments={envState.environments} value={envState.selected} onChange={setEnv} />
      <input
        type="search"
        className="sys-admin-search"
        value={templateFilter}
        onChange={event => setTemplateFilter(event.target.value)}
        placeholder={tab === "expansion" ? "按模板名称筛选（逗号分隔多个）" : "按资源栈匹配名称筛选"}
        aria-label="资源栈匹配筛选"
      />
      <button type="button" className="sys-admin-button" onClick={() => setRefreshTick(n => n + 1)}>
        <RefreshCw size={15} aria-hidden="true" />刷新
      </button>
      {envState.selected ? <>
        <input ref={specFileRef} type="file" accept=".xlsx,.xls,.csv" style={{ display: "none" }} onChange={importSpecExcel} />
        <button type="button" className="sys-admin-button" onClick={exportSpecExcel}>
          <Download size={15} aria-hidden="true" />导出 12 列 Excel
        </button>
        <button type="button" className="sys-admin-button" onClick={() => specFileRef.current?.click()}>
          <Upload size={15} aria-hidden="true" />导入规格 Excel
        </button>
      </> : null}
    </div>

    <div className="sys-admin-permission-nav" role="tablist" aria-label="规格视图">
      <button type="button" role="tab" aria-selected={tab === "specs"} className={tab === "specs" ? "sys-admin-button is-primary" : "sys-admin-button"} onClick={() => setTab("specs")}>
        服务规格切换（{specs.sums.length}）
      </button>
      <button type="button" role="tab" aria-selected={tab === "history"} className={tab === "history" ? "sys-admin-button is-primary" : "sys-admin-button"} onClick={() => setTab("history")}>
        规格变更历史（{history.total}）
      </button>
      <button type="button" role="tab" aria-selected={tab === "prevDiff"} className={tab === "prevDiff" ? "sys-admin-button is-primary" : "sys-admin-button"} onClick={() => setTab("prevDiff")}>
        历史规格对比（prev）
      </button>
      <button type="button" role="tab" aria-selected={tab === "expansion"} className={tab === "expansion" ? "sys-admin-button is-primary" : "sys-admin-button"} onClick={() => setTab("expansion")}>
        扩容 IaC 模板（{expansion.items.length}）
      </button>
    </div>

    {envState.error ? <p role="alert" className="sys-admin-error">{envState.error}</p> : null}
    {feedback.error ? <p role="alert" className="sys-admin-error">{feedback.error}</p> : null}
    {feedback.message ? <p role="status" className="sys-admin-registry-note">{feedback.message}</p> : null}

    {tab === "specs" ? <>
      {specs.error ? <p role="alert" className="sys-admin-error">{specs.error}</p> : null}
      <div className="sys-admin-table-wrap">
        <table className="sys-admin-table">
          <thead>
            <tr>
              <th>服务与资源栈</th>
              <th className="sys-admin-wide-cell">汇总资源（CPU / 内存 / 节点）</th>
              <th className="sys-admin-wide-cell">可选规格类型</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {specs.loading ? <tr><td colSpan={4} className="sys-admin-empty">正在读取服务规格…</td></tr> :
              specs.sums.length === 0 ? <tr><td colSpan={4} className="sys-admin-empty">当前环境暂无已登记服务规格记录。</td></tr> :
                specs.sums.map(sum => {
                  const types = Array.isArray(sum.specificationTypeList) ? sum.specificationTypeList : ["默认规格"];
                  const activeTypes = new Set(specs.rows.filter(r => r.templateMatch === sum.templateMatch && r.enableTag === "1").map(r => r.specificationType || "默认规格"));
                  return <tr key={sum.serviceName + "|" + sum.templateMatch}>
                    <td>
                      <strong>{sum.serviceName}</strong>
                      <div className="sys-admin-compact-detail">{sum.templateMatch}</div>
                    </td>
                    <td className="sys-admin-wide-cell">
                      {sum.cpuApplyTotal}C / {sum.memoryApplyTotal}Gi / {sum.nodeApplyTotal} 节点
                    </td>
                    <td className="sys-admin-wide-cell">{types.map(t => activeTypes.has(t) ? t + "（生效）" : t).join("、")}</td>
                    <td className="sys-admin-actions">
                      <button type="button" className="sys-admin-link" onClick={() => setPreviewTarget(sum.templateMatch)}>预览参数</button>
                      {types.map(t => <button key={"sw-" + t} type="button" className="sys-admin-link" onClick={() => switchSpec(sum.templateMatch, t)}>
                        切至「{t}」
                      </button>)}
                      {types.filter(t => !activeTypes.has(t)).map(t => <button key={"del-" + t} type="button" className="sys-admin-link" onClick={() => deleteInactiveSpec(sum.templateMatch, t)}>
                        删「{t}」
                      </button>)}
                      <button type="button" className="sys-admin-link" onClick={() => { setSaveAsTarget(sum.templateMatch); setNewSpecName(""); }}>
                        另存规格
                      </button>
                    </td>
                  </tr>;
                })}
          </tbody>
        </table>
      </div>
    </> : tab === "history" ? <>
      {history.error ? <p role="alert" className="sys-admin-error">{history.error}</p> : null}
      <div className="sys-admin-table-wrap">
        <table className="sys-admin-table">
          <thead>
            <tr>
              <th>服务 / 参数</th>
              <th className="sys-admin-wide-cell">变更动作与规格类型</th>
              <th className="sys-admin-wide-cell">资源配置</th>
              <th>操作时间</th>
            </tr>
          </thead>
          <tbody>
            {history.loading ? <tr><td colSpan={4} className="sys-admin-empty">正在读取规格变更历史…</td></tr> :
              history.items.length === 0 ? <tr><td colSpan={4} className="sys-admin-empty">暂无规格变更历史记录。</td></tr> :
                history.items.map(row => <tr key={row.id}>
                  <td>
                    <strong>{row.serviceName} · {row.parameterName}</strong>
                    <div className="sys-admin-compact-detail">{row.templateMatch} · {row.historyType} ({row.specificationType || "默认规格"})</div>
                  </td>
                  <td className="sys-admin-wide-cell">{row.historyType} · {row.specificationType || "默认规格"}</td>
                  <td className="sys-admin-wide-cell">CPU {row.cpuApply}/{row.cpuLimit} · Mem {row.memoryApply}/{row.memoryLimit} · {row.nodeApply} 节点</td>
                  <td>{row.createdTime || "—"}</td>
                </tr>)}
          </tbody>
        </table>
      </div>
    </> : tab === "prevDiff" ? <>
      {prevDiff.error ? <p role="alert" className="sys-admin-error">{prevDiff.error}</p> : null}
      {prevDiff.sums.length > 0 ? <div className="sys-admin-registry-note" style={{ marginBottom: 12 }}>
        {prevDiff.sums.map(s => <span key={s.templateMatch} style={{ marginRight: 16 }}>
          <strong>{s.templateMatch}</strong>（{s.serviceName || "—"}）：共 {s.itemCount} 项 · 节点总计 {s.nodeApplySum} · 来源 {s.source || "local-history"}
        </span>)}
      </div> : null}
      <div className="sys-admin-table-wrap">
        <table className="sys-admin-table">
          <thead>
            <tr>
              <th>资源栈 / 参数名</th>
              <th className="sys-admin-wide-cell">规格类型与来源动作</th>
              <th className="sys-admin-wide-cell">CPU / 内存 / 节点</th>
              <th>记录时间</th>
            </tr>
          </thead>
          <tbody>
            {prevDiff.loading ? <tr><td colSpan={4} className="sys-admin-empty">正在读取上一版本规格快照…</td></tr> :
              prevDiff.list.length === 0 ? <tr><td colSpan={4} className="sys-admin-empty">请在上方输入资源栈匹配名（或先加载服务规格列表）以查看 prev 规格快照。</td></tr> :
                prevDiff.list.map((row, idx) => <tr key={(row.id || row.parameterName) + "|" + idx}>
                  <td>
                    <strong>{row.templateMatch} · {row.parameterName}</strong>
                    <div className="sys-admin-compact-detail">{row.serviceName} · {row.specificationType || "默认规格"}</div>
                  </td>
                  <td className="sys-admin-wide-cell">{row.specificationType || "默认规格"} · {row.historyType || "current"}</td>
                  <td className="sys-admin-wide-cell">CPU {row.cpuApply}/{row.cpuLimit} · Mem {row.memoryApply}/{row.memoryLimit} · {row.nodeApply} 节点</td>
                  <td>{row.createdTime || "当前生效"}</td>
                </tr>)}
          </tbody>
        </table>
      </div>
    </> : <>
      {expansion.error ? <p role="alert" className="sys-admin-error">{expansion.error}</p> : null}
      <div className="sys-admin-table-wrap">
        <table className="sys-admin-table">
          <thead>
            <tr>
              <th>模板名称</th>
              <th className="sys-admin-wide-cell">服务名称</th>
              <th className="sys-admin-wide-cell">来源</th>
              <th>资源栈匹配</th>
            </tr>
          </thead>
          <tbody>
            {expansion.loading ? <tr><td colSpan={4} className="sys-admin-empty">正在检索扩容 IaC 模板…</td></tr> :
              expansion.items.length === 0 ? <tr><td colSpan={4} className="sys-admin-empty">暂无匹配的扩容模板。</td></tr> :
                expansion.items.map((item, idx) => <tr key={item.templateName + "|" + idx}>
                  <td><strong>{item.templateName}</strong></td>
                  <td className="sys-admin-wide-cell">{item.serviceName || "—"}</td>
                  <td className="sys-admin-wide-cell">{item.source || "—"}</td>
                  <td>{item.templateMatch || "—"}</td>
                </tr>)}
          </tbody>
        </table>
      </div>
    </>}

    {saveAsTarget ? <Modal className="sys-admin-modal" title={"另存为新规格 · " + saveAsTarget} close={() => setSaveAsTarget("")}>
      <form className="sys-admin-form" onSubmit={submitSaveAs}>
        <Field label="新规格类型名称">
          <input value={newSpecName} onChange={event => setNewSpecName(event.target.value)} maxLength={64} placeholder="例如 高可用规格 / 小规格" required autoFocus />
        </Field>
        <footer>
          <button type="button" className="sys-admin-button" onClick={() => setSaveAsTarget("")}>取消</button>
          <button className="sys-admin-button is-primary">确认另存</button>
        </footer>
      </form>
    </Modal> : null}

    {previewTarget ? <ActiveSpecPreviewModal templateMatch={previewTarget} environment={envState.selected} close={() => setPreviewTarget("")} /> : null}
  </section>;
}
