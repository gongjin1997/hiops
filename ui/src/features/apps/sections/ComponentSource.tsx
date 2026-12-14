import { useState } from "react";
import { Button, Checkbox, Input, Select } from "antd";
import { Field, HStack, VStack } from "@/components/Layout/Layout";
import { FormModal } from "@/components/Overlay/Forms";
import { Notice } from "@/components/Notice/Notice";
import { msg } from "@/i18n";
import { useConnectionChoices } from "../api";

const C = msg.apps.components;
const S = msg.apps.editor.steps.fields;
type Config = Record<string, unknown>;
type Props = { config: Config; readOnly?: boolean; update: (config: Config) => void };
const text = (value: unknown) => typeof value === "string" ? value : "";

// 旧齐套回填和内联内容只在用户确认改选后替换。打开或取消都不改步骤。
export function FileSource({ config, readOnly, update, sql = false }: Props & { sql?: boolean }) {
  const [tried, setTried] = useState(false);
  const [draft, setDraft] = useState<string>();
  const file = sql ? text(config.sqlFile) : text(config.filePath ?? config.sourcePath);
  const kit = text(config.kittingFile);
  const inline = !sql && typeof config.content === "string";
  const label = sql ? C.sqlFile : C.attachment;
  const replace = () => {
    const path = draft?.trim();
    if (!path) { setTried(true); return; }
    if (path === file) { setDraft(undefined); return; }
    const next = { ...config };
    if (sql) {
      delete next.sqlContent;
      delete next.sqlVersion;
      next.forceExecute = false;
      next.sqlFile = path;
    } else {
      if ("path" in next) next.targetPath = next.path;
      delete next.path;
      delete next.sourcePath;
      delete next.content;
      next.filePath = path;
    }
    delete next.kittingFile;
    update(next);
    setDraft(undefined);
  };
  return (
    <VStack gap={4}>
      <HStack>
        {file || (inline && C.inline)}
        {!readOnly && <Button size="small" onClick={() => { setDraft(file); setTried(false); }}>{C.replaceFile}</Button>}
      </HStack>
      {kit && <span>{C.kit}{msg.common.titleSep}{kit}</span>}
      {draft !== undefined && <FormModal open title={C.replaceFile} onClose={() => setDraft(undefined)}
        onSubmit={replace} submitText={C.replace}
        error={tried && !draft.trim() ? msg.common.fieldRequired(label) : undefined}>
        <VStack>
          <Notice type="warning">{sql ? C.sqlHint : C.sourceChanged}</Notice>
          <Field label={label} required><Input aria-label={label} value={draft} onChange={e => setDraft(e.target.value)} /></Field>
        </VStack>
      </FormModal>}
    </VStack>
  );
}

export function ComponentSQL({ env, config, readOnly, update }: Props & { env: string }) {
  const [q, setQ] = useState("");
  const [open, setOpen] = useState(false);
  const db = useConnectionChoices(env, q, open && !readOnly);
  const file = !!(config.sqlFile || config.kittingFile);
  return (
    <VStack gap={12}>
      <Field label={C.connection} required>
        <Select aria-label={C.connection} disabled={readOnly} onOpenChange={v => { setOpen(v); if (!v) setQ(""); }}
          showSearch={{ filterOption: false, onSearch: setQ }} loading={db.isLoading}
          notFoundContent={db.isError ? msg.common.errors.readFailed : db.isLoading ? msg.common.loading : msg.common.noOptions}
          value={text(config.connectionRef) || undefined} onChange={connectionRef => update({ ...config, connectionRef })}
          options={db.data?.items.map(item => ({ value: item.id, label: item.name, disabled: item.disabled }))} />
      </Field>
      {file ? <>
        <Field label={C.sqlFile}><FileSource sql config={config} update={update} readOnly={readOnly} /></Field>
        <Field label={S.sqlVersion} required>
          <Input aria-label={S.sqlVersion} disabled={readOnly} value={text(config.sqlVersion)}
            onChange={e => update({ ...config, sqlVersion: e.target.value })} />
        </Field>
        <Checkbox checked={config.forceExecute === true} disabled={readOnly}
          onChange={e => update({ ...config, forceExecute: e.target.checked })}>{C.force}</Checkbox>
      </> : <Field label={C.sqlText} required>
        <Input.TextArea rows={5} aria-label={C.sqlText} disabled={readOnly} value={text(config.sqlContent)}
          onChange={e => update({ ...config, sqlContent: e.target.value })} />
      </Field>}
    </VStack>
  );
}
