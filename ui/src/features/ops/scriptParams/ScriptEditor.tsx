import { useLayoutEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useLocation, useNavigate } from "react-router";
import { App, Input, Select } from "antd";
import { msg } from "@/i18n";
import { CodeEditor } from "@/components/Code/Code";
import { Field, Grid, Label, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer } from "@/components/Overlay/Forms";
import { authKeys, loginUrl, type Navigation } from "@/lib/auth";
import { isApiError } from "@/lib/request/errors";
import { opsKeys, useExecutionAccounts, type OpsScript } from "../api";
import { scriptCodeLanguage } from "../util";
import { readRows, rulesForSave, type Row } from "./declarations";
import { Rules } from "./Rules";
import { submitScript } from "./registry";
import L from "./messages.json";

const S = msg.ops.scripts;
type Props = { env: string; app: string; initial?: OpsScript; latest?: OpsScript[]; close: () => void };

export function ScriptEditor({ env, app, initial, latest, close }: Props) {
  const accounts = useExecutionAccounts(env);
  const client = useQueryClient();
  const { message } = App.useApp();
  const location = useLocation();
  const navigate = useNavigate();
  const [rows, setRows] = useState<Row[] | undefined>(() => initial ? readRows(initial, app) : []);
  const [name, setName] = useState(initial?.scriptName ?? "");
  const [desc, setDesc] = useState(initial?.scriptDesc ?? "");
  const [type, setType] = useState(initial?.type ?? "shell");
  const [user, setUser] = useState(initial?.executeUser ?? "");
  const [content, setContent] = useState(initial?.content ?? "#!/usr/bin/env bash\nset -euo pipefail\n");
  const [tried, setTried] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const pending = useRef<AbortController | null>(null);
  useLayoutEffect(() => () => pending.current?.abort(), []);

  const title = initial ? S.editTitle(initial.scriptName) : S.addTitle;
  const changed = !!initial && JSON.stringify(latest?.find(s => s.id === initial.id)) !== JSON.stringify(initial);
  if (!rows || changed) return <FormDrawer open title={title} readOnly onClose={close} onSubmit={close}>
    <Notice type="warning">{changed ? L.changed : L.missing}</Notice>
  </FormDrawer>;

  const allowed = () => {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env));
    return !nav?.error && nav?.data?.environmentId === env &&
      ["ops.record:read", "ops.script:write"].every(p => nav.data?.permissions.includes(p));
  };
  const save = async () => {
    if (pending.current || !allowed()) return;
    setTried(true);
    setError("");
    const paramRules = rulesForSave(rows);
    if (!paramRules || !name.trim() || !content.trim()) return;
    const controller = new AbortController();
    const { signal } = controller;
    pending.current = controller;
    setBusy(true);
    try {
      const result = await submitScript(env, initial?.id, {
        scriptName: name.trim(), scriptDesc: desc, type, content, executeUser: user, paramRules,
        grade: initial?.grade ?? "ordinary", outputs: initial?.outputs ?? [],
      }, signal);
      if (signal.aborted || !allowed()) return;
      if (!result || (initial && result.id !== initial.id) || !readRows(result, app)) {
        setError(L.response);
        return;
      }
      close();
      void message.success(S.saved);
      void client.invalidateQueries({ queryKey: opsKeys.scripts(env) });
    } catch (e) {
      if (signal.aborted || !allowed()) return;
      if (isApiError(e) && e.status === 401) {
        void navigate(loginUrl(location.pathname + location.search), { replace: true });
      } else if (isApiError(e) && [403,404].includes(e.status)) {
        setError(L.denied);
        void client.invalidateQueries({ queryKey: authKeys.navigation(env) });
      } else setError(isApiError(e) && [400,409,422].includes(e.status) ? e.message || L.failed : L.unknown);
    } finally {
      pending.current = null;
      if (!signal.aborted) setBusy(false);
    }
  };
  const display = content.replace(/\r\n?/g, "\n");
  return <FormDrawer open title={title} size={720} submitting={busy} error={error}
    onClose={close} onSubmit={() => void save()}>
    <VStack gap={16}>
      <Grid cols={2}>
        <Field label={S.name} required error={tried && !name.trim() ? msg.common.fieldRequired(S.name) : undefined}>
          <Input aria-label={S.name} value={name} disabled={busy} onChange={e => setName(e.target.value)} />
        </Field>
        <VStack gap={4}>
          <Label required>{S.type}</Label>
          <Select aria-label={S.type} disabled={busy} value={type} onChange={setType}
            options={Object.entries(S.types).map(([value, label]) => ({ value, label }))} />
        </VStack>
      </Grid>
      <Grid cols={2}>
        <VStack gap={4}>
          <Label optional>{S.execUser}</Label>
          <Select aria-label={S.execUser} disabled={busy} allowClear showSearch optionFilterProp="label"
            value={user || undefined} onChange={v => setUser(v ?? "")}
            options={(accounts.data ?? []).map(a => ({ value: a.username, label: a.name + " (" + a.username + ")" }))} />
        </VStack>
        <VStack gap={4}>
          <Label optional>{S.description}</Label>
          <Input aria-label={S.description} disabled={busy} value={desc} onChange={e => setDesc(e.target.value)} />
        </VStack>
      </Grid>
      <Rules rows={rows} change={next => { setRows(next); setError(""); }} tried={tried} busy={busy} />
      <Field label={S.content} required error={tried && !content.trim() ? msg.common.fieldRequired(S.content) : undefined}>
        <CodeEditor value={display} onChange={v => { if (!busy && v !== display) setContent(v); }}
          language={scriptCodeLanguage(type)} readOnly={busy} ariaLabel={S.content} minHeight={320} />
      </Field>
    </VStack>
  </FormDrawer>;
}
