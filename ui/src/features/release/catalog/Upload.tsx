// 上传制品：发起发布时就地上传，上传后核对回执与列表，并把新制品选进表单。制品的列表和下载在“运维作业 › 软件仓库”。
import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { App, Form, Input } from "antd";
import type { Access } from "./access";
import { base, check } from "./data";
import { useOperation } from "./operation";
import { acceptable, upload } from "./transfers";
import L from "./messages.json";
import { FileField, FormDrawer, useUnsavedGuard } from "@/foundation";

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
