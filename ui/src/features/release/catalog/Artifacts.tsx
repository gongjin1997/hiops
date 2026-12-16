import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { App, Button, Form, Input } from "antd";
import { DataTable, type Column } from "@/components/DataTable/DataTable";
import { msg } from "@/i18n";
import { CopyText, Mono, Time } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer, useUnsavedGuard } from "@/components/Overlay/Forms";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { formatBytes } from "@/lib/format";
import type { Access } from "./access";
import { artifacts, base, check, formatName, fresh, type Artifact } from "./data";
import { useOperation } from "./operation";
import { acceptable, download, upload } from "./transfers";
import L from "./messages.json";

export function Upload({ s, close, choose }: { s: Access; close: () => void; choose?: (id: string) => void }) {
  const [form] = Form.useForm<{ name: string; version: string }>();
  const [file, setFile] = useState<File>();
  const [dirty, setDirty] = useState(false);
  const { message } = App.useApp();
  const client = useQueryClient();
  const { run, error, busy } = useOperation(s);
  useUnsavedGuard(dirty);
  return <FormDrawer open title={L.upload} size={480} readOnly={error === L.unavailable} submitting={busy} dirty={dirty} onSubmit={() => form.submit()}
    onClose={() => { if (!busy) close(); }} error={error} submitText={L.upload}>
    <Form layout="vertical" form={form} disabled={busy} onValuesChange={() => setDirty(true)}
      onFinish={({ name, version }) => void run(async signal => {
        if (!acceptable(file)) throw new Error(L.invalid);
        const result = await upload(s, name.trim(), version.trim(), file, signal);
        const key = [...base(s), "artifacts"];
        await client.cancelQueries({ queryKey: key });
        check(s, signal);
        client.setQueryData(key, result.rows);
        choose?.(result.id);
        void message.success(L.uploadSuccess);
        close();
      }, true)}>
      <Form.Item label={L.artifact} name="name" rules={[{ required: true, whitespace: true }]}><Input maxLength={128} /></Form.Item>
      <Form.Item label={L.version} name="version" rules={[{ required: true, whitespace: true }]}><Input maxLength={64} /></Form.Item>
      <Form.Item label={L.file} name="file" extra={L.limit} getValueProps={() => ({})}
        getValueFromEvent={e => e.target.files?.[0]} rules={[{ required: true }, { validator: (_, f) => acceptable(f) ? Promise.resolve() : Promise.reject(L.fileError) }]}>
        <input type="file" disabled={busy} aria-label={L.file} onChange={e => setFile(e.target.files?.[0])} />
      </Form.Item>
    </Form>
  </FormDrawer>;
}

export function Artifacts({ s }: { s: Access }) {
  const query = useQuery({ ...fresh, queryKey: [...base(s), "artifacts"], queryFn: ({ signal }) => artifacts(s, signal) });
  const [open, setOpen] = useState(false);
  const { message } = App.useApp();
  const { busy, error, run } = useOperation(s);
  const columns: Column<Artifact>[] = [
    { key: "name", title: L.artifact, dataIndex: "name", ellipsis: true },
    { key: "version", title: L.version, render: (_, r) => <Mono>{r.version}</Mono> },
    { key: "format", title: L.format, width: 190, priority: 1, render: (_, r) => formatName(r.packageFormat) ?? msg.common.empty },
    { key: "filename", title: L.filename, dataIndex: "filename", ellipsis: true, priority: 3 },
    { key: "size", title: L.size, width: 106, render: (_, r) => formatBytes(r.size) },
    { key: "digest", title: L.digest, priority: 1, width: 184, render: (_, r) => <CopyText value={r.sha256} head={8} /> },
    { key: "operator", title: L.operator, width: 148, render: (_, r) => <CopyText value={r.createdBy} head={5} /> },
    { key: "at", title: L.uploaded, width: 188, render: (_, r) => r.createdAt ? <Time value={r.createdAt} /> : msg.common.empty },
    { key: "actions", title: L.action, width: 140, render: (_, r) =>
      <Button type="link" disabled={busy || query.isFetching} onClick={() => void run(async signal => {
        await download(s, r, signal);
        void message.success(L.downloaded);
      })}>{L.download}</Button> },
  ];
  return <>
    <Toolbar onRefresh={() => void query.refetch()} refreshing={query.isFetching} updatedAt={query.dataUpdatedAt}
      actions={s.upload && <Button type="primary" disabled={busy || query.isFetching || query.isError} onClick={() => setOpen(true)}>{L.upload}</Button>} />
    {error && <Notice type="error">{error}</Notice>}
    <DataTable columns={columns} data={query.error ? [] : query.data ?? []} rowKey={r => r.id} query={query} empty={{ title: L.empty }} />
    {open && <Upload s={s} close={() => setOpen(false)} />}
  </>;
}
