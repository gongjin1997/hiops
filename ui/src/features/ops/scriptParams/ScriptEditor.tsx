import { useLayoutEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useLocation, useNavigate } from "react-router";
import { App, Input, Select, Flex, Row as AntRow, Col } from "antd";
import { msg } from "@/i18n";
import { CodeEditor } from "@/components/Code/Code";
import { authKeys, loginUrl, type Navigation } from "@/lib/auth";
import { isApiError } from "@/lib/request/errors";
import { opsKeys, type OpsScript } from "../api";
import { AccountSelect, type Choice } from "../JobAccount";
import { scriptCodeLanguage } from "../util";
import { readRows, rulesForSave, type Row } from "./declarations";
import { Rules } from "./Rules";
import { submitScript } from "./registry";
import L from "./messages.json";
import { Field, FormDrawer, Notice } from "@/foundation";

const S = msg.ops.scripts;
type Props = { env: string; app: string; initial?: OpsScript; latest?: OpsScript[]; close: () => void };

export function ScriptEditor({ env, app, initial, latest, close }: Props) {
  const client = useQueryClient();
  const { message } = App.useApp();
  const location = useLocation();
  const navigate = useNavigate();
  const [rows, setRows] = useState<Row[] | undefined>(() => initial ? readRows(initial, app) : []);
  const [name, setName] = useState(initial?.scriptName ?? "");
  const [desc, setDesc] = useState(initial?.scriptDesc ?? "");
  const [type, setType] = useState(initial?.type ?? "shell");
  const [account, setAccount] = useState<Choice | undefined>(() =>
    initial?.executeUser ? { id: initial.executeUser, name: initial.executeUser } : undefined,
  );
  const [accountInvalid, setAccountInvalid] = useState<string>();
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
    if (pending.current || !allowed() || accountInvalid) return;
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
        scriptName: name.trim(), scriptDesc: desc, type, content, executeUser: account?.id ?? "", paramRules,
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
      } else {
        if (isApiError(e) && e.status === 422) {
          const field = e.fieldErrors.find(f => f.field === "executeUser");
          if (field) setAccountInvalid(field.message || msg.ops.accountChoice.invalid);
        }
        setError(isApiError(e) && [400,409,422].includes(e.status) ? e.message || L.failed : L.unknown);
      }
    } finally {
      pending.current = null;
      if (!signal.aborted) setBusy(false);
    }
  };
  const display = content.replace(/\r\n?/g, "\n");
  return <FormDrawer open title={title} size={720} submitting={busy} error={error}
    onClose={close} onSubmit={() => void save()}>
    <Flex vertical gap={16}>
      <AntRow gutter={[24, 16]}>
        <Col xs={24} lg={12}><Field label={S.name} required error={tried && !name.trim() ? msg.common.fieldRequired(S.name) : undefined}>
          <Input aria-label={S.name} value={name} disabled={busy} onChange={e => setName(e.target.value)} />
        </Field></Col>
        <Col xs={24} lg={12}><Field label={S.type} required>
          <Select aria-label={S.type} disabled={busy} value={type} onChange={setType}
            options={Object.entries(S.types).map(([value, label]) => ({ value, label }))} />
        </Field></Col>
      </AntRow>
      <AntRow gutter={[24, 16]}>
        <Col xs={24} lg={12}><Field label={S.execUser}>
          <AccountSelect
            env={env}
            label={S.execUser}
            value={account}
            onChange={(next) => { setAccount(next); setAccountInvalid(undefined); setError(""); }}
            invalid={accountInvalid}
            onInvalid={setAccountInvalid}
            busy={busy}
          />
        </Field></Col>
        <Col xs={24} lg={12}><Field label={S.description}>
          <Input aria-label={S.description} disabled={busy} value={desc} onChange={e => setDesc(e.target.value)} />
        </Field></Col>
      </AntRow>
      <Rules rows={rows} change={next => { setRows(next); setError(""); }} tried={tried} busy={busy} />
      <Field label={S.content} required error={tried && !content.trim() ? msg.common.fieldRequired(S.content) : undefined}>
        <CodeEditor value={display} onChange={v => { if (!busy && v !== display) setContent(v); }}
          language={scriptCodeLanguage(type)} readOnly={busy} ariaLabel={S.content} minHeight={320} placeholder={msg.common.scriptPlaceholder} />
      </Field>
    </Flex>
  </FormDrawer>;
}
