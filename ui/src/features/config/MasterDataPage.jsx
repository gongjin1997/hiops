// 基础数据（P6-10，DESIGN.md 7.10：企业、区域、安全域唯一来源与删除引用保护）。
import React, { useState } from "react";
import {
  Button,
  DataTable,
  FormField,
  Input,
  Modal,
  PageCard,
  Select,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { normalizeList } from "../../lib/format";

export default function MasterDataPage() {
  const { activeEnvId } = useAuth();
  const toast = useToast();
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState({ sourceType: "region", sourceName: "", code: "", description: "" });

  const q = useQuery(["master-data", activeEnvId], () => api.get(envPath(activeEnvId, "/master-data")), { enabled: Boolean(activeEnvId) });

  return (
    <PageCard>
      <Toolbar updatedAt={q.updatedAt} onRefresh={q.refetch} right={<Button variant="primary" icon="plus" onClick={() => setOpen(true)}>新建基础数据</Button>} />
      <DataTable
        loading={q.loading}
        error={q.error}
        onRetry={q.refetch}
        rows={normalizeList(q.data)}
        emptyTitle="暂无基础数据"
        emptyDesc="企业、区域、安全域为主机资产与区域规则的唯一权威来源。"
        columns={[
          { key: "sourceName", title: "名称", render: (r) => <span className="name">{r.sourceName || r.name}</span> },
          { key: "sourceType", title: "层级类型", render: (r) => <Tag>{r.sourceType || "region"}</Tag> },
          { key: "code", title: "编码", mono: true },
          { key: "description", title: "说明" },
          {
            key: "actions",
            title: "操作",
            render: (r) => (
              <Button variant="link" className="danger-text" onClick={async () => {
                try {
                  await api.del(envPath(activeEnvId, `/master-data/${encodeURIComponent(r.id)}`));
                  q.refetch();
                  toast.success("已删除基础数据");
                } catch (err) { toast.error(err.message); }
              }}>删除</Button>
            ),
          },
        ]}
      />
      <Modal open={open} title="新建基础数据" onClose={() => setOpen(false)} footer={<><Button onClick={() => setOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/master-data"), form);
          toast.success("基础数据已保存");
          setOpen(false);
          q.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="类型">
          <Select
            value={form.sourceType}
            onChange={(e) => setForm({ ...form, sourceType: e.target.value })}
            options={[
              { value: "enterprise", label: "企业（enterprise）" },
              { value: "region", label: "区域（region）" },
              { value: "security_domain", label: "安全域（security_domain）" },
            ]}
          />
        </FormField>
        <FormField label="名称" required><Input value={form.sourceName} onChange={(e) => setForm({ ...form, sourceName: e.target.value })} /></FormField>
        <FormField label="编码" required><Input value={form.code} onChange={(e) => setForm({ ...form, code: e.target.value })} /></FormField>
        <FormField label="说明" optional><Input value={form.description} onChange={(e) => setForm({ ...form, description: e.target.value })} /></FormField>
      </Modal>
    </PageCard>
  );
}
