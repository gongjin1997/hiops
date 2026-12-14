import { useState } from "react";
import { Button, Form, Input, Select } from "antd";
import { Download } from "lucide-react";
import { msg } from "@/i18n";
import { DataTable, TIME_WIDTH, type Column } from "@/components/DataTable/DataTable";
import { CopyText, Mono, Person, Time } from "@/components/Display/Display";
import { LinkButton } from "@/components/IconButton/IconButton";
import { HStack, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormModal } from "@/components/Overlay/Forms";
import { Tag } from "@/components/Status/Status";
import { errorText } from "@/lib/query/action";
import { isApiError } from "@/lib/request/errors";
import { exportTemplate } from "../api";
import { product, validVersion, type TemplateVersion, type useVersions } from "./requests";
import L from "./messages.json";
import s from "./versions.module.css";

type Versions = ReturnType<typeof useVersions>;
const T = msg.apps.templates;
export function VersionSelect({ list, version, onChange, label, disabled, frozen }: {
  list: Versions; version?: string; onChange: (version: string) => void; label?: string; disabled?: boolean; frozen?: boolean;
}) {
  const options = (list.data?.items ?? []).map(item => ({
    value: item.version, label: item.version + (item.current ? " · " + L.current : ""),
  }));
  return <Select aria-label={label ?? L.select} className={s.select} loading={list.isFetching}
    placeholder={frozen ? version + " · " + L.pinned : list.isFetching ? L.loading : L.select} notFoundContent={L.empty} disabled={disabled || list.isError}
    value={!frozen && options.some(o => o.value === version) ? version : undefined} onChange={onChange}
    showSearch={{ optionFilterProp: "label" }} options={options} />;
}

export async function downloadVersion(env: string, id: string, version: string, revision: string) {
  if (!version || !revision) throw new Error(L.unverified);
  const res = await exportTemplate(env, id, { version, revision });
  if (res.template?.id !== id || res.template.version !== version || res.template.revision !== revision) throw new Error(L.unavailable);
  const blob = new Blob([JSON.stringify(res, null, 2)], { type: "application/json;charset=utf-8" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = res.template.name + "-" + version + ".json";
  a.click();
  URL.revokeObjectURL(url);
}

export function VersionTable({ list, onView, onExport }: {
  list: Versions; onView: (version: string) => void; onExport: (row: TemplateVersion) => void;
}) {
  const columns: Column<TemplateVersion>[] = [
    { key: "name", title: L.title, render: (_, r) => <VStack gap={4}>
      <HStack><Mono>{r.version}</Mono>{r.current && <Tag>{L.current}</Tag>}</HStack>
      <Sub>{product(r) ? T.sourceVersion : T.sourceLocal}</Sub>
      <CopyText value={r.revision} head={8} />
    </VStack> },
    { key: "description", title: msg.apps.editor.description, render: (_, r) => r.description || msg.common.empty },
    { key: "steps", title: T.cols.steps, width: 82, align: "right", render: (_, r) => r.stepCount ?? msg.common.empty },
    { key: "count", title: L.count, width: 96, align: "right", render: (_, r) => r.deployCount ?? msg.common.empty },
    { key: "groups", title: L.groups, priority: 1, render: (_, r) => r.runGroups?.length ?
      r.runGroups.map(g => <div key={JSON.stringify([g.id, g.version])}>{[g.name || L.group, g.version].filter(Boolean).join(" · ")}</div>) : msg.common.empty },
    { key: "time", title: L.by + " / " + T.cols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) =>
      <VStack gap={4}><Person name={r.updatedBy} /><Time value={r.updatedAt} /></VStack> },
    { key: "ops", title: T.cols.actions, width: 96, render: (_, r) => <HStack>
      <LinkButton onClick={() => onView(r.version)}>{L.view}</LinkButton>
      <Button type="text" size="small" aria-label={T.export + " " + r.version} icon={<Download size={14} />} onClick={() => onExport(r)} />
    </HStack> },
  ];
  return <DataTable columns={columns} data={list.data?.items} query={list} rowKey={r => r.version} empty={{ title: L.empty }} />;
}

export type VersionFields = { version: string; description: string };
export function VersionDialog({ description, previous, list, error, pending, onClose, onSubmit, onEdit }: {
  previous?: VersionFields; onEdit: () => void;
  description: string; list: Versions; error: unknown; pending: boolean; onClose: () => void; onSubmit: (value: VersionFields) => void;
}) {
  const [form] = Form.useForm<VersionFields>();
  const [dirty, setDirty] = useState(false);
  const field = isApiError(error) && error.fieldErrors.find(f => f.field === "version");
  const duplicate = isApiError(error) && error.status === 409 && error.message.includes(L.duplicateCode);
  const issue = field ? field.message : duplicate ? errorText(error) : undefined;
  return <FormModal open title={L.branch} onClose={onClose} onSubmit={() => form.submit()} dirty={dirty}
    submitText={L.branchSubmit} submitting={pending} error={error && !issue ? errorText(error) : undefined}>
    <VStack gap={16}>
      <Notice>{L.branchInfo}</Notice>
      <Form form={form} layout="vertical" initialValues={previous ?? { description }} disabled={pending}
        onValuesChange={() => { setDirty(true); onEdit(); }}
        onFinish={onSubmit}>
        <Form.Item name="version" label={L.branchName} help={issue} validateStatus={issue ? "error" : undefined}
          rules={[{ required: true, validator: (_, v?: string) => {
            if (!v || !validVersion(v)) return Promise.reject(new Error(L.invalid));
            if (list.data?.items.some(row => row.version === v)) return Promise.reject(new Error(L.duplicate));
            return Promise.resolve();
          } }]}>
          <Input autoFocus />
        </Form.Item>
        <Form.Item name="description" label={msg.apps.editor.description}><Input.TextArea rows={3} /></Form.Item>
      </Form>
    </VStack>
  </FormModal>;
}
