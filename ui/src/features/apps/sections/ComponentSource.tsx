import { useState } from "react";
import { useMatch } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { Button, Input, Radio } from "antd";
import { Field, HStack, Sub, VStack } from "@/components/Layout/Layout";
import { FormModal } from "@/components/Overlay/Forms";
import { useConfirm } from "@/components/Overlay/Confirm";
import { Notice } from "@/components/Notice/Notice";
import { msg } from "@/i18n";
import type { StepInputField } from "../api";
import { fieldError, replaceSource, stepLabel, text, type Config, type Issue } from "../stepInputs";
import { ConnectionChoice, KitFiles, type KitSelection } from "./StepCandidates";
import M from "../stepMessages.json";
import { AttachmentPicker } from "../attachmentCandidates/AttachmentPicker";
import { currentScope, useAttachmentScope } from "../attachmentCandidates/scope";
import A from "../attachmentCandidates/messages.json";

const C = msg.apps.components;
type Props = {
  env: string; config: Config; readOnly?: boolean; update: (config: Config) => void;
  issues: Issue[]; fields: StepInputField[];
};

export function ComponentSQL({ env, config, readOnly, update, issues, fields }: Props) {
  const confirm = useConfirm();
  const legacy = Object.hasOwn(config, "target");
  const choose = async (connectionRef: string) => {
    if (readOnly || !connectionRef || (connectionRef === config.connectionRef && !legacy)) return;
    if (legacy && !await confirm({ title: C.replace, content: M.legacyTarget, okText: C.replace, warning: true })) return;
    const next: Config = { ...config, connectionRef };
    if (legacy) delete next.target;
    update(next);
  };
  return <div data-field="connectionRef"><Field label={C.connection} required={fields.find(f => f.key === "connectionRef")?.required}
    error={fieldError(issues, "connectionRef")}>
    <ConnectionChoice env={env} value={text(config.connectionRef)} disabled={readOnly} onSelect={name => void choose(name)} />
    {legacy && !readOnly && <Notice type="warning">{M.legacyTarget}</Notice>}
  </Field></div>;
}

// 附件、齐套文件与直接 SQL 三者互斥。已有来源以独立草稿更换，取消不回写。
type FileProps = Props & { sql: boolean };

export function FileSource(props: FileProps) {
  // 组件库也用这份来源表单。附件候选仅用于普通部署模板的文件分发。
  const template = useMatch("/console/env/:env/apps/templates/*");
  return !props.sql && template ? <TemplateFileSource {...props} matched={template.params.env === props.env} />
    : <SourceEditor {...props} />;
}

function TemplateFileSource({ matched, ...props }: FileProps & { matched: boolean }) {
  const scope = useAttachmentScope(props.env);
  return <SourceEditor key={JSON.stringify([scope, matched, props.readOnly])} {...props} template
    scope={matched ? scope : undefined} />;
}

function SourceEditor({ env, config, readOnly, update, sql, fields, issues, template, scope }: FileProps & {
  template?: boolean; scope?: string;
}) {
  const client = useQueryClient();
  const fileKey = sql ? "sqlFile" : "filePath";
  const file = text(config[fileKey] ?? (!sql ? config.sourcePath : undefined));
  const kit = text(config.kittingFile);
  const inline = !sql && "content" in config;
  const source = file ? fileKey : kit ? "kittingFile" : sql && "sqlContent" in config ? "sqlContent" : fileKey;
  const [draft, setDraft] = useState<{ key: string; value: string }>();
  const [choice, setChoice] = useState<KitSelection>();
  const [picked, setPicked] = useState<KitSelection>();
  const [tried, setTried] = useState(false);
  const sources = fields.filter(f => f.choice === "source" && [fileKey, "kittingFile", "sqlContent"].includes(f.key));
  const direct = source === "sqlContent";
  const error = fieldError(issues, fileKey, "kittingFile", ...(sql ? ["sqlContent"] : []),
    ...(direct ? ["forceExecute", "sqlVersion"] : []));
  const label = sql ? C.sqlFile : template ? A.label : C.attachment;
  const attachment = template && draft?.key === "filePath";
  const attachmentSource = sources.find(f => f.key === "filePath");
  const close = () => { setDraft(undefined); setChoice(undefined); setTried(false); };
  const replace = () => {
    if (!draft || readOnly) return;
    if (attachment && (!scope || !attachmentSource || attachmentSource.unavailableReason || currentScope(client, env) !== scope)) return;
    const key = draft.key;
    const path = key === "kittingFile" ? choice?.item.relPath : key === "sqlContent" ? draft.value : draft.value.trim();
    if (!path?.trim()) { setTried(true); return; }
    const unchanged = key === source && path === (direct ? config.sqlContent : file || kit) &&
      (key !== "kittingFile" || (picked?.version === choice?.version && picked?.item.sha256 === choice?.item.sha256));
    if (!unchanged || inline || (attachment && "sourcePath" in config) || (file && kit && !("hostInfos" in config)) ||
      (direct && (config.sqlVersion || config.forceExecute)) || (file && "sourcePath" in config && "filePath" in config)) {
      update(replaceSource(config, sql, key, path));
      setPicked(choice);
    }
    close();
  };
  const unavailable = sources.find(f => f.key === "kittingFile")?.unavailableReason;
  return <div data-field="file-source"><Field label={direct ? C.sqlText : kit && !file ? C.kit : label} required error={error}>
    {direct ?
      <Input.TextArea rows={5} aria-label={C.sqlText} disabled={readOnly} maxLength={2000}
        value={text(config.sqlContent)} onChange={e => update({ ...config, sqlContent: e.target.value })} /> :
      <HStack>{file || (inline ? C.inline : kit || M.missingSource)}</HStack>}
    {kit && file && <Sub>{C.kit}{msg.common.titleSep}{kit}</Sub>}
    {kit && !file && unavailable && <Sub>{unavailable}</Sub>}
    {picked && picked.item.relPath === kit && <Sub>{picked.item.sha256}</Sub>}
    {!readOnly && <HStack>
      <Button size="small" onClick={() => {
        setDraft({ key: direct ? "sqlContent" : fileKey, value: direct ? text(config.sqlContent) : template ? "" : file });
      }}>{C.replaceFile}</Button>
    </HStack>}
    {!readOnly && draft && <FormModal open title={C.replaceFile} onClose={close}
      onSubmit={replace} submitText={C.replace} error={tried ? attachment ? A.pick : msg.common.fieldRequired(stepLabel(draft.key)) : undefined}>
      <VStack gap={12}>
        {!!(file || kit || inline || direct) && <Notice type="warning">{sql ? M.replaceSql : C.sourceChanged}</Notice>}
        <Radio.Group aria-label={M.source} value={draft.key}
          options={sources.map(f => ({ value: f.key, label: f.key === "filePath" ? M.attachment : f.key === "sqlContent" ? M.direct : f.key === "sqlFile" ? M.sqlObject : stepLabel(f.key) }))}
          onChange={e => { setChoice(undefined); setTried(false); setDraft({ key: e.target.value, value: "" }); }} />
        {attachment ? <>
          {file && <Sub>{A.current}{msg.common.colon}{file}</Sub>}
          {!scope ? <Notice type="warning">{A.denied}</Notice> :
            !attachmentSource || attachmentSource.unavailableReason ? <Notice type="warning">{A.missing}</Notice> :
            <AttachmentPicker env={env} scope={scope} value={draft.value}
              select={value => { setDraft({ key: "filePath", value }); setTried(false); }} />}
        </> : draft.key === "kittingFile" ? <>
          {unavailable && <Notice type="warning">{unavailable}</Notice>}
          <KitFiles env={env} selected={choice} select={v => { setChoice(v); setTried(false); }} />
        </> : draft.key === "sqlContent" ?
          <Field label={C.sqlText} required><Input.TextArea rows={5} maxLength={2000} aria-label={C.sqlText}
            value={draft.value} onChange={e => { setDraft({ ...draft, value: e.target.value }); setTried(false); }} /></Field> :
          <Field label={label} required><Input aria-label={label} value={draft.value}
            onChange={e => { setDraft({ ...draft, value: e.target.value }); setTried(false); }} /></Field>}
      </VStack>
    </FormModal>}
  </Field></div>;
}
