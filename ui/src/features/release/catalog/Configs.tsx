import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { App, Button, Form, Input, Select, Spin } from "antd";
import { DiffViewer } from "@/components/Code/Code";
import { DataTable, type Column } from "@/components/DataTable/DataTable";
import { CopyText } from "@/components/Display/Display";
import { EnvironmentCandidate } from "@/components/EnvironmentCandidate/EnvironmentCandidate";
import { useCandidateCheck, type Selection } from "@/components/EnvironmentCandidate/api";
import { Grid, HStack, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer, useUnsavedGuard } from "@/components/Overlay/Forms";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useListState } from "@/lib/list";
import { isApiError } from "@/lib/request/errors";
import type { Access } from "./access";
import { base, check, configs, fresh, history, report, type Configuration, type Revision } from "./data";
import { contentOK, saveConfig } from "./configuration";
import { useOperation } from "./operation";
import L from "./messages.json";

type Drawer = { file?: Revision; readOnly?: boolean };
type Entry = { name: string; environment: Selection; content?: string };

function Compare({ rows }: { rows: Configuration[] }) {
  const [left, setLeft] = useState(rows[1] ?? rows[0]);
  const [right, setRight] = useState(rows[0]);
  const options = rows.map(r => ({ value: r.versionId, label: "v" + r.version }));
  const select = (label: string, current: Configuration, change: (value: Configuration) => void) =>
    <Form.Item label={label}>
      <Select aria-label={label} value={current.versionId} options={options}
        onChange={id => change(rows.find(r => r.versionId === id)!)} />
      <CopyText value={current.versionId} />
    </Form.Item>;
  return <>
    <Grid cols={2}>{select(L.left, left, setLeft)}{select(L.right, right, setRight)}</Grid>
    <DiffViewer before={left.content} after={right.content} />
  </>;
}

function Editor({ s, view: { file, readOnly }, close }: { s: Access; view: Drawer; close: (saved?: Revision) => void }) {
  const [form] = Form.useForm<Entry>();
  // The keyed page remounts on an authority change. Background identity refreshes must not replace the draft.
  const [origin] = useState(s);
  const [rows, setRows] = useState<Configuration[]>([]);
  const [before, setBefore] = useState<Configuration>();
  const [conflict, setConflict] = useState(false);
  const [latest, setLatest] = useState<Configuration>();
  const [dirty, setDirty] = useState(false);
  const [failure, setFailure] = useState("");
  const [reload, setReload] = useState(0);
  const content = Form.useWatch("content", form) ?? "";
  const { busy, error, run } = useOperation(s);
  const verify = useCandidateCheck(s.env, !file && s.settings);
  useUnsavedGuard(dirty);
  useEffect(() => {
    if (!file) return;
    const task = new AbortController();
    void history(origin, file, task.signal).then(items => {
      if (task.signal.aborted) return;
      setBefore(items[0]);
      setRows(items);
      if (!readOnly) form.setFieldValue("content", items[0].content);
    }).catch(err => { if (!task.signal.aborted) setFailure(report(err)); });
    return () => task.abort();
  }, [origin, file, form, readOnly, reload]);

  const save = (entry: Entry) => void run(async signal => {
    if (readOnly || conflict || !s.edit || (!!file !== !!before)) return;
    if (!before) await verify(entry.environment);
    try {
      const saved = await saveConfig(s, before ?? { name: entry.name.trim(), environment: entry.environment.id }, before, entry.content ?? "", signal);
      check(s, signal);
      close(saved);
    } catch (err) {
      if (signal.aborted) return;
      if (!before || !isApiError(err) || err.status !== 409) throw err;
      setLatest(undefined);
      setConflict(true);
    }
  }, true);
  const loading = !!file && !rows.length;
  return <FormDrawer open title={file ? (readOnly ? L.history : L.edit) + " · " + file.name : L.add}
    dirty={dirty} error={error} submitting={busy} readOnly={readOnly || conflict || loading || error === L.unavailable}
    onClose={() => { if (!busy) close(); }} onSubmit={() => form.submit()}>
    {loading ? failure ? <Notice type="error" action={<Button onClick={() => { setFailure(""); setReload(v => v + 1); }}>{L.retry}</Button>}>{failure}</Notice> : <Spin /> :
      readOnly ? <Compare rows={rows} /> :
      <Form layout="vertical" form={form} disabled={busy} onValuesChange={() => setDirty(true)} onFinish={save}>
        {before ? <Form.Item label={L.target}><HStack>{before.environment} · v{before.version}<CopyText value={before.versionId} /></HStack></Form.Item> :
          <Grid cols={2}>
            <Form.Item name="name" label={L.config} rules={[{ required: true, whitespace: true }]}><Input maxLength={128} /></Form.Item>
            <EnvironmentCandidate env={s.env} field="environment" />
          </Grid>}
        <Form.Item label={L.body} name="content" rules={[{ validator: (_, v) => contentOK(v ?? "") ? Promise.resolve() : Promise.reject(L.contentLimit) }]}>
          <Input.TextArea rows={10} autoComplete="off" spellCheck={false} />
        </Form.Item>
        {conflict && before && <VStack gap={12}>
          <Notice type="warning" title={L.conflict}>{L.preserve}</Notice>
          {!latest ? <Button loading={busy} onClick={() => void run(async signal => {
            const current = (await history(s, before, signal))[0];
            if (current.version <= before.version) throw new Error(L.invalid);
            setLatest(current);
          })}>{L.readLatest}</Button> :
          <>
            <HStack>{L.compareDraft} · v{latest.version}<CopyText value={latest.versionId} /></HStack>
            <DiffViewer before={latest.content} after={content} />
            <Button onClick={() => { setBefore(latest); setConflict(false); }}>{L.adopt}</Button>
          </>}
        </VStack>}
      </Form>}
  </FormDrawer>;
}

export function Configs({ s }: { s: Access }) {
  const query = useQuery({ ...fresh, queryKey: [...base(s), "configs"], queryFn: ({ signal }) => configs(s, signal) });
  const list = useListState({ filterKeys: ["environment"] });
  const target = list.filters.environment;
  const rows = query.error ? [] : query.data ?? [];
  const [view, setView] = useState<Drawer>();
  const { message } = App.useApp();
  const columns: Column<Revision>[] = [
    { key: "name", title: L.config, dataIndex: "name", ellipsis: true },
    { key: "target", title: L.target, dataIndex: "environment" },
    { key: "revision", title: L.revision, width: 96, render: (_, r) => "v" + r.version },
    { key: "id", title: L.configId, render: (_, r) => <CopyText value={r.versionId} /> },
    { key: "actions", title: L.action, width: 214, render: (_, file) => <HStack gap={4}>
      <Button type="link" disabled={query.isFetching} onClick={() => setView({ file, readOnly: true })}>{L.history}</Button>
      {s.edit && <Button type="link" disabled={query.isFetching} onClick={() => setView({ file })}>{L.edit}</Button>}
    </HStack> },
  ];
  return <>
    <Toolbar filters={[{ key: "environment", label: L.target, value: target,
      options: [...new Set(rows.map(r => r.environment))].map(value => ({ value, label: value })),
      onChange: value => list.setFilter("environment", value) }]} filtered={list.filtered} onReset={list.reset} onRefresh={() => void query.refetch()} refreshing={query.isFetching} updatedAt={query.dataUpdatedAt}
      actions={s.edit && s.settings && <Button type="primary" disabled={query.isFetching || query.isError} onClick={() => setView({})}>{L.add}</Button>} />
    <DataTable columns={columns} data={target ? rows.filter(r => r.environment === target) : rows} rowKey={r => r.id} query={query} empty={{ title: target ? L.missing : L.emptyConfigs }} />
    {view && <Editor s={s} view={view} close={saved => {
      setView(undefined);
      if (saved) {
        void message.success(L.updated);
        void query.refetch();
      }
    }} />}
  </>;
}
