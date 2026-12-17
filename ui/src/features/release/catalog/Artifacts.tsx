import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { App, Button, Form, Input } from "antd";
import { msg } from "@/i18n";
import { formatBytes } from "@/lib/format";
import type { Access } from "./access";
import { artifacts, base, check, formatName, fresh, type Artifact } from "./data";
import { useOperation } from "./operation";
import { acceptable, download, upload } from "./transfers";
import L from "./messages.json";
import { CopyText, DataTable, FileField, FormDrawer, Mono, Notice, Person, RowActions, Time, TIME_WIDTH, useUnsavedGuard, type Column } from "@/foundation";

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
      <Form.Item label={L.file} name="file" extra={L.limit}
        rules={[{ required: true }, { validator: (_, f) => acceptable(f) ? Promise.resolve() : Promise.reject(L.fileError) }]}>
        <FileField disabled={busy} aria-label={L.file} value={file} onChange={setFile} />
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
    { key: "version", title: L.version, width: 112, render: (_, r) => <Mono>{r.version}</Mono> },
    { key: "format", title: L.format, width: 144, render: (_, r) => formatName(r.packageFormat) ?? msg.common.empty },
    { key: "filename", title: L.filename, width: 180, defaultHidden: true, dataIndex: "filename", ellipsis: true },
    { key: "size", title: L.size, width: 96, align: "right", render: (_, r) => formatBytes(r.size) },
    { key: "digest", title: L.digest, width: 184, defaultHidden: true, render: (_, r) => <CopyText value={r.sha256} head={8} /> },
    { key: "operator", title: L.operator, width: 136, defaultHidden: true, render: (_, r) => <Person name={r.createdBy} /> },
    { key: "at", title: L.uploaded, width: TIME_WIDTH, render: (_, r) => r.createdAt ? <Time value={r.createdAt} /> : msg.common.empty },
    {
      key: "actions",
      title: L.action,
      width: 88,
      render: (_, r) => (
        <RowActions
          actions={[{
            key: "download",
            label: L.download,
            disabled: busy || query.isFetching,
            disabledReason: msg.common.loading,
            onClick: () => void run(async signal => {
              await download(s, r, signal);
              void message.success(L.downloaded);
            }),
          }]}
        />
      ),
    },
  ];
  return <>
    <DataTable
      id="release.artifacts"
      variant="bare"
      toolbar={{
        onRefresh: () => void query.refetch(),
        refreshing: query.isFetching,
        updatedAt: query.dataUpdatedAt,
        actions: s.upload && <Button type="primary" disabled={busy || query.isFetching || query.isError} onClick={() => setOpen(true)}>{L.upload}</Button>,
      }}
      notice={error && <Notice type="error">{error}</Notice>} columns={columns} data={query.error ? [] : query.data ?? []} rowKey={r => r.id} query={query} empty={{ title: L.empty }} />
    {open && <Upload s={s} close={() => setOpen(false)} />}
  </>;
}
