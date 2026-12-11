// 配置中心（P6-10，DESIGN.md 7.10 + P5-08：标签、配置项、敏感项加密脱敏与按权限审计数显明文、不可变历史修订）。
import React, { useState } from "react";
import {
  Button,
  DataTable,
  FormField,
  Input,
  Modal,
  OneTimeSecret,
  PageCard,
  Select,
  Switch,
  Tabs,
  Tag,
  TextArea,
  Toolbar,
  useToast,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatTime, normalizeList } from "../../lib/format";

export default function ConfigCenterPage() {
  const { activeEnvId, hasPermission } = useAuth();
  const toast = useToast();
  const [tab, setTab] = useState("items"); // items | labels
  const [itemOpen, setItemOpen] = useState(false);
  const [labelOpen, setLabelOpen] = useState(false);
  const [itemForm, setItemForm] = useState({ labelId: "", key: "", value: "", sensitive: false, description: "" });
  const [labelName, setLabelName] = useState("");
  const [historyItem, setHistoryItem] = useState(null);
  const [revealed, setRevealed] = useState(null);

  const labelsQ = useQuery(["cc-labels", activeEnvId], () => api.get(envPath(activeEnvId, "/config-center/labels")), { enabled: Boolean(activeEnvId) });
  const itemsQ = useQuery(["cc-items", activeEnvId], () => api.get(envPath(activeEnvId, "/config-center/items")), { enabled: Boolean(activeEnvId) && tab === "items" });
  const histQ = useQuery(
    ["cc-item-history", activeEnvId, historyItem?.id],
    () => api.get(envPath(activeEnvId, `/config-center/items/${encodeURIComponent(historyItem.id)}/history`)),
    { enabled: Boolean(activeEnvId && historyItem?.id) },
  );

  const labels = normalizeList(labelsQ.data);

  async function saveItem() {
    if (!itemForm.key.trim()) {
      toast.warning("请填写配置键名");
      return;
    }
    try {
      const body = {
        labelId: itemForm.labelId || undefined,
        key: itemForm.key.trim(),
        sensitive: itemForm.sensitive,
        description: itemForm.description.trim(),
      };
      if (itemForm.sensitive) body.secretValue = itemForm.value;
      else body.value = itemForm.value;
      await api.post(envPath(activeEnvId, "/config-center/items"), body);
      toast.success("配置项已保存");
      setItemOpen(false);
      setItemForm({ labelId: "", key: "", value: "", sensitive: false, description: "" });
      itemsQ.refetch();
    } catch (err) {
      toast.error(err.message);
    }
  }

  async function revealItem(item) {
    try {
      const res = await api.post(envPath(activeEnvId, `/config-center/items/${encodeURIComponent(item.id)}/reveal`), {});
      setRevealed({ key: item.key, value: res.value || res.secretValue || "" });
      toast.info("已解密查看明文并写入审计日志");
    } catch (err) {
      toast.error(err.message);
    }
  }

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "items", label: "配置项", count: normalizeList(itemsQ.data).length },
          { key: "labels", label: "配置标签", count: labels.length },
        ]}
      />
      {revealed ? (
        <div style={{ padding: "12px 24px 0" }}>
          <OneTimeSecret
            title={`敏感配置明文 · ${revealed.key}`}
            secret={revealed.value}
            warning="此次明文读取已写入不可变环境审计日志，阅后请立即收起。"
            onClose={() => setRevealed(null)}
          />
        </div>
      ) : null}

      {tab === "items" ? (
        <>
          <Toolbar
            updatedAt={itemsQ.updatedAt}
            onRefresh={itemsQ.refetch}
            right={<Button variant="primary" icon="plus" onClick={() => setItemOpen(true)}>新建配置项</Button>}
          />
          <DataTable
            loading={itemsQ.loading}
            error={itemsQ.error}
            onRetry={itemsQ.refetch}
            rows={normalizeList(itemsQ.data)}
            emptyTitle="暂无配置项"
            columns={[
              { key: "key", title: "数据键（Data ID）", mono: true, render: (r) => <span className="name">{r.key}</span> },
              {
                key: "value",
                title: "值",
                mono: true,
                render: (r) => (r.sensitive ? <Tag tone="warning" icon="lock">已设置</Tag> : r.value ?? "—"),
              },
              { key: "description", title: "说明" },
              { key: "updatedAt", title: "更新时间", num: true, render: (r) => formatTime(r.updatedAt) },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <div className="actions">
                    {r.sensitive && hasPermission("config.item:reveal") ? (
                      <Button variant="link" onClick={() => revealItem(r)}>显示明文</Button>
                    ) : null}
                    <Button variant="link" onClick={() => setHistoryItem(r)}>历史</Button>
                    <Button
                      variant="link"
                      className="danger-text"
                      onClick={async () => {
                        try {
                          await api.del(envPath(activeEnvId, `/config-center/items/${encodeURIComponent(r.id)}`));
                          itemsQ.refetch();
                          toast.success("已删除配置项");
                        } catch (err) { toast.error(err.message); }
                      }}
                    >
                      删除
                    </Button>
                  </div>
                ),
              },
            ]}
          />
        </>
      ) : (
        <>
          <Toolbar updatedAt={labelsQ.updatedAt} onRefresh={labelsQ.refetch} right={<Button variant="primary" icon="plus" onClick={() => setLabelOpen(true)}>新建标签</Button>} />
          <DataTable
            loading={labelsQ.loading}
            rows={labels}
            emptyTitle="暂无配置标签"
            columns={[
              { key: "name", title: "标签名称", render: (r) => <span className="name">{r.name || r.labelName}</span> },
              { key: "id", title: "标签编号", mono: true },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <Button variant="link" className="danger-text" onClick={async () => {
                    try {
                      await api.del(envPath(activeEnvId, `/config-center/labels/${encodeURIComponent(r.id)}`));
                      labelsQ.refetch();
                      toast.success("已删除标签");
                    } catch (err) { toast.error(err.message); }
                  }}>删除</Button>
                ),
              },
            ]}
          />
        </>
      )}

      <Modal open={itemOpen} title="新建配置项" onClose={() => setItemOpen(false)} footer={<><Button onClick={() => setItemOpen(false)}>取消</Button><Button variant="primary" onClick={saveItem}>保存</Button></>}>
        <FormField label="所属标签" optional>
          <Select value={itemForm.labelId} placeholder="默认全局标签" onChange={(e) => setItemForm({ ...itemForm, labelId: e.target.value })} options={labels.map((l) => ({ value: l.id, label: l.name || l.labelName }))} />
        </FormField>
        <FormField label="配置键 Key" required><Input value={itemForm.key} onChange={(e) => setItemForm({ ...itemForm, key: e.target.value })} /></FormField>
        <FormField label="敏感加密存储"><Switch checked={itemForm.sensitive} onChange={(v) => setItemForm({ ...itemForm, sensitive: v })} label="启用密钥环加密（列表脱敏为“已设置”）" /></FormField>
        <FormField label="配置值" required><TextArea value={itemForm.value} onChange={(e) => setItemForm({ ...itemForm, value: e.target.value })} /></FormField>
        <FormField label="说明" optional><Input value={itemForm.description} onChange={(e) => setItemForm({ ...itemForm, description: e.target.value })} /></FormField>
      </Modal>

      <Modal open={labelOpen} size="sm" title="新建配置标签" onClose={() => setLabelOpen(false)} footer={<><Button onClick={() => setLabelOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post(envPath(activeEnvId, "/config-center/labels"), { name: labelName.trim() });
          toast.success("标签已创建");
          setLabelOpen(false);
          setLabelName("");
          labelsQ.refetch();
        } catch (err) { toast.error(err.message); }
      }}>保存</Button></>}>
        <FormField label="标签名称" required><Input value={labelName} onChange={(e) => setLabelName(e.target.value)} /></FormField>
      </Modal>

      <Modal open={Boolean(historyItem)} size="lg" title={`修订历史 · ${historyItem?.key || ""}`} onClose={() => setHistoryItem(null)}>
        <DataTable
          compact
          inset
          loading={histQ.loading}
          rows={normalizeList(histQ.data)}
          emptyTitle="暂无修订记录"
          columns={[
            { key: "revision", title: "版本", num: true },
            { key: "value", title: "快照值", mono: true, render: (r) => (historyItem?.sensitive ? "已设置" : r.value ?? "—") },
            { key: "actor", title: "修改人" },
            { key: "createdAt", title: "时间", num: true, render: (r) => formatTime(r.createdAt) },
          ]}
        />
      </Modal>
    </PageCard>
  );
}
