import { useState } from "react";
import { useMatch } from "react-router";
import { Button, Checkbox, Input, InputNumber, Select, Flex } from "antd";
import { CodeEditor } from "@/components/Code/Code";
import { HostPicker } from "@/components/HostPicker/HostPicker";
import { msg } from "@/i18n";
import { useRegisteredScripts, type StepInputField, type TemplateParam, type TemplateStep } from "../api";
import { changed, configKey, fieldError, isApproved, required, scriptConfig, stepLabel, text,
  type Config, type Issue } from "../stepInputs";
import { ScriptParameters } from "../scriptParameters/ScriptParameters";
import { ScriptPreview } from "../scriptPreview/ScriptPreview";
import { ManifestChoice, manifestField } from "../manifestChoice/ManifestChoice";
import { AccountField } from "../hostOperations/AccountFields";
import { FileFields } from "../hostOperations/FileFields";
import { fileAction, hostAction } from "../hostOperations/declarations";
import O from "../hostOperations/messages.json";
import { StepAccount } from "../executionAccount/StepAccount";
import { ComponentSQL, FileSource } from "./ComponentSource";
import { paramKind } from "../parameters";
import { NewHostParameter } from "./NewHostParameter";
import H from "./hostParamMessages.json";
import M from "../stepMessages.json";
import s from "../apps.module.css";
import { Field, FormModal, Hint, Notice, useConfirm } from "@/foundation";

const C = msg.apps.components;
const S = msg.apps.editor.steps.fields;
type Props = {
  env: string; fields: StepInputField[]; config: Config; issues: Issue[];
  readOnly?: boolean; update: (config: Config) => void;
};
const has = (fields: StepInputField[], key: string) => fields.some(f => f.key === key);

function ScriptSource({ env, fields, config, update, issues, readOnly, template }: Props & { template: boolean }) {
  const scripts = useRegisteredScripts(env);
  const confirm = useConfirm();
  const direct = "scriptContent" in config || "script" in config;
  const choices = (scripts.data ?? []).filter(isApproved);
  const current = choices.find(x => x.id === config.scriptId);
  const digest = text(config.scriptDigest);
  const error = fieldError(issues, "scriptId", "scriptDigest", "scriptName", "scriptContent", "scriptType");
  const mismatch = digest && current && current.sha256 !== digest;
  const paramKeys = Array.isArray(config.scriptParams) ? config.scriptParams.map(row => text(row?.key)) : Object.keys(config.params ?? {});
  const showNames = !template || !has(fields, "params");
  const rules = showNames ? current?.paramRules : undefined;
  const invalidParams = rules && paramKeys.filter(key => !Object.hasOwn(rules, key));
  const change = async (id?: string) => {
    const script = choices.find(x => x.id === id);
    if (readOnly || (id && !script) || (id && id === config.scriptId && !mismatch && !direct)) return;
    if ((config.scriptId || config.scriptName || digest || direct) && !await confirm({
      title: C.replace, content: <Flex vertical gap={8}>
        {id ? C.scriptChanged : M.directChange}
        {script?.executeUser && <Hint>{S.execUser} · {script.executeUser}</Hint>}
        {showNames && script?.paramRules && <Hint>{M.params} · {Object.keys(script.paramRules).join(", ") || msg.common.empty}</Hint>}
      </Flex>, okText: C.replace, warning: true,
    })) return;
    update(scriptConfig(config, script));
  };
  const body = text(config[configKey("scriptContent", config)]);
  // CodeMirror 按 LF 读取换行。仅转换显示值，未编辑时保留原文、旧字段和摘要。
  const content = body.replace(/\r\n?/g, "\n");
  const language = ["python", "python3"].includes(text(config.scriptType).trim().toLowerCase()) ? "python" : "shell";
  const edit = (value: string) => {
    if (readOnly || value === content) return;
    update({ ...scriptConfig(config), scriptType: config.scriptType || "shell", scriptContent: value });
  };
  return <Flex vertical gap={8} data-field="script-source">
    {has(fields, "scriptId") && <Field label={S.scriptId} error={!direct && error} required={!direct}>
      <Flex gap={8} align="center">
        <Flex vertical gap={16} className="hi-fill">
          <Select aria-label={S.scriptId} disabled={readOnly} showSearch={{ optionFilterProp: "label" }}
            value={text(config.scriptId) || undefined} onSelect={id => void change(id)}
            loading={scripts.isLoading} notFoundContent={scripts.isError ? msg.common.errors.readFailed : msg.common.noOptions}
            options={choices.map(sc => ({ value: sc.id, label: (sc.scriptName || sc.name || sc.id) + " (" + (sc.type || "shell") + ")" }))} />
        </Flex>
        {template && !direct && current && !scripts.isError &&
          <ScriptPreview env={env} id={current.id} pinned={config.scriptDigest} />}
      </Flex>
      {scripts.isError && !readOnly && <Button size="small" onClick={() => void scripts.refetch()}>{msg.common.retry}</Button>}
    </Field>}
    {!!config.scriptId && !current && !scripts.isLoading && <Hint>{M.unverified}</Hint>}
    {!!digest && <Hint>{M.scriptDigest} · {digest}</Hint>}
    {mismatch && <Notice type="warning" action={!readOnly && <Button size="small"
      onClick={() => void change(current.id)}>{M.reselect}</Button>}>{M.mismatch}</Notice>}
    {!!current && !digest && <Hint>{M.pending}</Hint>}
    {rules && <Hint>{M.params} · {Object.keys(rules).join(", ") || msg.common.empty}</Hint>}
    {!!invalidParams?.length && <Notice type="warning">{M.rules} {invalidParams.join(", ")}</Notice>}
    {has(fields, "scriptContent") && (direct ? <>
      {has(fields, "scriptType") && <Field label={M.scriptType}>
        <Select aria-label={M.scriptType} disabled={readOnly} value={text(config.scriptType) || "shell"}
          onChange={type => update({ ...config, scriptType: type })} options={["shell", "python"].map(value => ({ value }))} />
      </Field>}
      <Field label={M.scriptContent} error={error} required>
        {template ?
          <CodeEditor ariaLabel={M.scriptContent} value={content} language={language} readOnly={readOnly} onChange={edit} placeholder={msg.common.scriptPlaceholder} /> :
          <Input.TextArea aria-label={M.scriptContent} value={body} rows={5} disabled={readOnly} onChange={e => edit(e.target.value)} />}
        <Hint>{M.inline}</Hint>
      </Field>
    </> : !readOnly && <Flex gap={8} wrap align="center"><Button size="small" onClick={() => void change()}>{M.direct}</Button></Flex>)}
  </Flex>;
}

type HostCreation = { addHostParam?: (param: TemplateParam) => void };
const createHostKey = "new-host";
const reference = (key: string) => "${" + key + "}";

function Hosts({ env, readOnly, params, value, onChange, error, addHostParam }: HostCreation & {
  env: string; readOnly?: boolean; params: TemplateParam[]; value: unknown;
  onChange: (value: unknown) => void; error?: string;
}) {
  const choices = params.filter(p => p.key && paramKind(p) === "host");
  const expr = typeof value === "string" && value.includes("${");
  const filled = Array.isArray(value) ? value.length > 0 : !!value;
  const [ref, setRef] = useState(expr || (!!addHostParam && !filled));
  const [creating, setCreating] = useState(false);
  const options = choices.map(p => ({ value: reference(p.key), label: p.label || p.key }));
  if (addHostParam) options.push({ value: createHostKey, label: H.title });
  const confirm = useConfirm();
  const toggle = async () => {
    if (filled && !await confirm({ title: M.hostSwitch, okText: C.replace, warning: true })) return;
    setRef(!(ref || expr));
    if (filled) onChange(undefined);
  };
  const names = Array.isArray(value) ? value.map(v => text(v?.hostName ?? v)).filter(Boolean) :
    text(value).split(",").map(v => v.trim()).filter(Boolean);
  return <Flex vertical gap={4}>
    {ref || expr ? <Select aria-label={M.hostRef} disabled={readOnly} value={text(value) || null}
      placeholder={addHostParam ? H.choose : M.hostRef} status={error ? "error" : undefined}
      onChange={v => v === createHostKey ? setCreating(true) : onChange(v)} options={options} /> :
      <HostPicker env={env} value={names} onChange={onChange} disabled={readOnly} valueKey="hostName" status={error ? "error" : undefined} />}
    {!readOnly && (!!choices.length || ref || expr || addHostParam) && <Flex gap={8} wrap align="center">
      {(!!choices.length || ref || expr || !filled) &&
        <Button size="small" onClick={() => void toggle()}>{ref || expr ? M.specific : M.hostRef}</Button>}
      {addHostParam && !ref && !expr && filled &&
        <Button size="small" onClick={() => setCreating(true)}>{H.title}</Button>}
    </Flex>}
    {creating && addHostParam && <NewHostParameter params={params} replacing={filled} onCancel={() => setCreating(false)}
      onCreate={param => {
        addHostParam(param);
        onChange(reference(param.key));
        setRef(true);
        setCreating(false);
      }} />}
  </Flex>;
}

function OctalMode({ value, disabled, onChange }: { value: unknown; disabled?: boolean; onChange: (v?: number) => void }) {
  const [input, setInput] = useState<string>();
  const [invalid, setInvalid] = useState(false);
  return <>
    <Input aria-label={M.mode} placeholder={M.modeHint} disabled={disabled} inputMode="numeric"
      value={input ?? (typeof value === "number" ? value.toString(8).padStart(4, "0") : "")}
      onBlur={() => { setInput(undefined); setInvalid(false); }}
      onChange={event => {
        const v = event.target.value;
        const valid = /^0?[0-7]{0,3}$/.test(v);
        setInvalid(!valid);
        if (!valid) return;
        setInput(v);
        onChange(v ? Number.parseInt(v, 8) : undefined);
      }} />
    {invalid && <span role="alert" className={s.invalid}>{M.modeInvalid}</span>}
  </>;
}

type Pair = { key: string; value: string };
function PairRows({ rows, name, readOnly, update, issues }: {
  rows: Pair[]; name: string; readOnly?: boolean; update: (rows: Pair[]) => void; issues: Issue[];
}) {
  return <Flex vertical gap={8}>
    {rows.map((row, i) => <div className={s.inputRow} key={i}>
      {(["key", "value"] as const).map(k => {
        const path = name + "[" + i + "]." + k;
        const error = fieldError(issues, path, name + "." + row?.key);
        return <Flex vertical key={k} gap={4} data-field={path}>
          <Input disabled={readOnly} aria-label={stepLabel(name) + " " + (i + 1) + " " + M[k]} placeholder={M[k]}
            value={text(row?.[k])} status={error ? "error" : undefined}
            onChange={e => update(rows.map((item, j) => i === j ? { ...item, [k]: e.target.value } : item))} />
          {error && <span role="alert" className={s.invalid}>{error}</span>}
        </Flex>;
      })}
      {!readOnly && <Button onClick={() => update(rows.filter((_, j) => i !== j))}>{msg.common.remove}</Button>}
    </div>)}
    {!readOnly && <Flex gap={8} wrap align="center"><Button size="small" onClick={() => update([...rows, { key: "", value: "" }])}>{M.addRow}</Button></Flex>}
  </Flex>;
}

// 字符串映射独立暂存，重复键不能覆盖已填的另一行。旧数组按原行结构更新。
function Pairs({ name, value, array, readOnly, issues, update }: {
  name: string; value: unknown; array: boolean; readOnly?: boolean; issues: Issue[]; update: (value: unknown) => void;
}) {
  const [draft, setDraft] = useState<Pair[]>();
  if (array) return <PairRows rows={Array.isArray(value) ? value : []} name={name} issues={issues} update={update} readOnly={readOnly} />;
  const rows = Object.entries(value ?? {}).map(([key, v]) => ({ key, value: text(v) }));
  const invalid = draft && (draft.some(r => !r.key.trim()) || new Set(draft.map(r => r.key)).size !== draft.length);
  return <Flex vertical gap={8}>
    {!!rows.length && <PairRows rows={rows} name={name} issues={issues} readOnly update={() => undefined} />}
    {!readOnly && <Flex gap={8} wrap align="center"><Button size="small" onClick={() => setDraft(rows)}>{M.editParams}</Button></Flex>}
    {draft && !readOnly && <FormModal open title={stepLabel(name)} submitText={msg.common.save}
      onClose={() => setDraft(undefined)} error={invalid ? M.keyDuplicate : undefined}
      onSubmit={() => {
        if (invalid) return;
        update(Object.fromEntries(draft.map(r => [r.key, r.value])));
        setDraft(undefined);
      }}>
      <PairRows rows={draft} name={name} issues={issues} update={setDraft} />
    </FormModal>}
  </Flex>;
}

export function StepFields({ step, params, addHostParam, ...props }: Props & HostCreation & { step: TemplateStep; params: TemplateParam[] }) {
  const { env, fields, readOnly, config, issues, update } = props;
  const template = useMatch("/console/env/:env/apps/templates/*");
  const container = template && step.type === "containerDeploy" && fields.find(f => manifestField(f.key));
  const sql = step.type === "sqlTool";
  const script = step.type === "script";
  const file = step.type === "sendFile";
  const operation = hostAction(step.type);
  const source = fields.find(f => f.choice === "source");
  const direct = sql && "sqlContent" in config && !config.sqlFile && !config.kittingFile;
  return <Flex vertical gap={12}>
    {fileAction(step.type) && <Notice type="warning">{O.guard}</Notice>}
    {(step.type === "delGroup" || step.type === "delUser") && <Notice type="warning">{O.danger}</Notice>}
    {fields.map(field => {
      const { key, type } = field;
      if (container && manifestField(key)) {
        if (field !== container) return null;
        return <ManifestChoice key={key} {...props} readOnly={readOnly || template.params.env !== env} />;
      }
      const name = configKey(key, config);
      const val = config[name];
      const error = fieldError(issues, key);
      const write = (v: unknown) => update(changed(config, name, v));
      const locked = readOnly || !!field.unavailableReason;
      if (operation && key === "fileParams") return <FileFields key={key} type={step.type} params={params}
        fields={field.fields ?? []} value={val} issues={issues} update={write} locked={locked} />;
      if (operation && key !== "hosts" && key !== "execUser") return <AccountField key={key} type={step.type}
        component={!template} field={field} config={config} update={update} error={error} locked={locked} />;
      if (field.choice === "source") {
        if (field !== source) return null;
        if (script) return <ScriptSource key={key} {...props} template={!!template} />;
        if (file || sql) return <FileSource key={key} {...props} sql={sql} />;
      }
      if (sql && key === "connectionRef") return <ComponentSQL key={key} {...props} />;
      if (sql && direct && (key === "sqlVersion" || key === "forceExecute")) return null;
      if (script && ["scriptDigest", "scriptType", "scriptContent", "scriptId"].includes(key)) return null;
      if (script && key === "scriptName" && !val) return null;
      const label = Object.hasOwn(S, key) ? S[key as keyof typeof S] : stepLabel(key);
      return <div key={key} data-field={key}><Field label={label} required={required(field, config)} error={error}>
        {key === "execUser" && type === "string" && (script || file || operation) && template ?
          <StepAccount env={env} locked={locked || template.params.env !== env} scriptId={script ? text(config.scriptId) : undefined}
            invalid={!!error} value={text(val)} choose={id => {
              const next: Config = { ...config, execUser: id };
              delete next.executeUser;
              update(next);
            }} /> :
          type === "hosts" ? <Hosts key={JSON.stringify([step.key, !!addHostParam, !!locked])} env={env} params={params}
          addHostParam={locked ? undefined : addHostParam} value={val} onChange={write} readOnly={locked} error={error} /> :
          template && script && key === "params" && type === "stringMap" &&
            (config.scriptId || !("scriptContent" in config || "script" in config)) ?
            <ScriptParameters key={step.key} env={env} config={config} update={update} errors={issues}
              locked={!!locked || template.params.env !== env || !has(fields, "scriptId")} /> :
          type === "replacements" || type === "stringMap" ?
            <Pairs name={key} value={val} array={type === "replacements" || name === "scriptParams"}
              update={write} issues={issues} readOnly={locked} /> :
          type === "boolean" ? <Checkbox aria-label={label} disabled={locked} checked={val === true}
            onChange={e => write(e.target.checked)} /> :
          type === "integer" && key === "mode" ? <OctalMode value={val} disabled={locked} onChange={write} /> :
          type === "integer" ? <InputNumber controls={false} disabled={locked} aria-label={label} precision={0} min={0}
            value={typeof val === "number" ? val : null} onChange={write} /> :
          type === "string" ? <Input aria-label={label} disabled={locked || key === "scriptName"} value={text(val)}
            status={error ? "error" : undefined} onChange={e => write(e.target.value)} /> :
          <Hint>{M.unknown}</Hint>}
        {field.unavailableReason && <Hint>{field.unavailableReason}</Hint>}
      </Field></div>;
    })}
  </Flex>;
}
