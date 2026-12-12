// 配置中心（DESIGN.md 7.10、F14、R1）：按标签分组的键值配置。
// 左栏标签列表；右栏是所选标签的键值表格（键等宽、值、敏感开关只写不读、说明），抽屉表单编辑，
// 支持“批量粘贴”（每行 键=值 解析进表格，保存前以 DiffViewer 展示差异），不提供整段代码编辑（D26）。
import { useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { Button, Form, Input, Select, Switch } from "antd";
import { ClipboardPaste, Eye, EyeOff, Plus, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { DiffViewer } from "@/components/Code/Code";
import { DataTable, NameLink, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { HStack, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { envHref } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction, errorText } from "@/lib/query/action";
import {
  configApi,
  configKeys,
  useConfigItems,
  useConfigLabels,
  useDeployTargets,
  type ConfigItem,
  type ConfigItemInput,
  type ConfigLabel,
} from "../api";
import { compact, useDeleteConfirm, useEnvAccess } from "../util";
import s from "../config.module.css";

const T = msg.config;
const ALL_LABEL = "__all__";
const DEFAULT_LABEL = "default";

interface ParsedKV {
  key: string;
  value: string;
}

/** 解析批量粘贴的每行 键=值（跳过空行与 # 注释行）。 */
function parseKeyValueLines(raw: string): { entries: ParsedKV[]; badLines: number[] } {
  const entries: ParsedKV[] = [];
  const badLines: number[] = [];
  const seen = new Map<string, number>();
  const lines = raw.split(/\r?\n/);
  lines.forEach((line, idx) => {
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith("#")) return;
    const eq = trimmed.indexOf("=");
    if (eq <= 0) {
      badLines.push(idx + 1);
      return;
    }
    const key = trimmed.slice(0, eq).trim();
    const value = trimmed.slice(eq + 1).trim();
    if (!key) {
      badLines.push(idx + 1);
      return;
    }
    const prevIdx = seen.get(key);
    if (prevIdx !== undefined) {
      entries[prevIdx] = { key, value };
    } else {
      seen.set(key, entries.length);
      entries.push({ key, value });
    }
  });
  return { entries, badLines };
}

export function ConfigCenterPage({ tab }: { tab?: "items" | "groups" }) {
  const { env, can } = useEnvAccess();
  const navigate = useNavigate();
  const list = useListState({ filterKeys: ["label"] });
  const labels = useConfigLabels(env);
  const items = useConfigItems(env);
  const confirmDelete = useDeleteConfirm();
  const [labelModal, setLabelModal] = useState(false);
  const [itemDrawer, setItemDrawer] = useState<{ item?: ConfigItem } | null>(null);
  const [pasteOpen, setPasteOpen] = useState(false);
  const [revealed, setRevealed] = useState<Record<string, string>>({});

  const canWrite = can("config.item:write");
  const canReveal = can("config.item:reveal");
  const selectedLabel = list.filters.label || (tab === "groups" ? ALL_LABEL : ALL_LABEL);

  const labelList = useMemo(() => labels.data?.items ?? [], [labels.data]);
  const allItems = useMemo(() => items.data?.items ?? [], [items.data]);

  const labelName = useMemo(() => {
    const m = new Map<string, string>();
    for (const l of labelList) m.set(l.id, l.name);
    return (id: string | undefined) => (!id || id === DEFAULT_LABEL ? T.items.defaultGroup : m.get(id) ?? T.items.defaultGroup);
  }, [labelList]);

  const countByLabel = useMemo(() => {
    const m = new Map<string, number>();
    for (const it of allItems) {
      const k = it.labelId || DEFAULT_LABEL;
      m.set(k, (m.get(k) ?? 0) + 1);
    }
    return m;
  }, [allItems]);

  const rows = useMemo(() => {
    const q = list.q.toLowerCase();
    return allItems.filter((it) => {
      if (selectedLabel !== ALL_LABEL && (it.labelId || DEFAULT_LABEL) !== selectedLabel) return false;
      if (!q) return true;
      return it.key.toLowerCase().includes(q) || (it.description ?? "").toLowerCase().includes(q);
    });
  }, [allItems, selectedLabel, list.q]);
  const paged = rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize);

  const removeItem = useAction((id: string) => configApi.deleteItem(env, id), {
    success: T.items.deleted,
    invalidate: [configKeys.items(env)],
    errorToast: false,
  });
  const removeLabel = useAction((id: string) => configApi.deleteLabel(env, id), {
    success: T.groups.deleted,
    invalidate: [configKeys.labels(env), configKeys.items(env)],
    errorToast: false,
    onSuccess: () => {
      if (selectedLabel && selectedLabel !== ALL_LABEL && selectedLabel !== DEFAULT_LABEL) {
        list.setFilter("label", undefined);
      }
    },
  });
  const reveal = useAction((id: string) => configApi.revealItem(env, id), {
    onSuccess: (res) => setRevealed((prev) => ({ ...prev, [res.id]: res.value })),
  });

  const activeLabelObj = labelList.find((l) => l.id === selectedLabel);

  const columns = compact<Column<ConfigItem>>([
    {
      key: "key",
      title: T.items.cols.key,
      render: (_, r) => (
        <NameLink to={envHref(env, `config/items/${encodeURIComponent(r.id)}`)}>
          <Mono>{r.key}</Mono>
        </NameLink>
      ),
    },
    selectedLabel === ALL_LABEL && {
      key: "group",
      title: T.items.cols.group,
      render: (_, r) => labelName(r.labelId),
    },
    {
      key: "value",
      title: T.items.cols.value,
      render: (_, r) => {
        if (!r.sensitive) {
          return <span className={s.preview} title={r.value}><Mono>{r.value || msg.common.empty}</Mono></span>;
        }
        const plain = revealed[r.id];
        return (
          <HStack gap={8} nowrap>
            <Tag>{T.items.encrypted}</Tag>
            {plain !== undefined ? (
              <span className={s.preview} title={plain}><Mono>{plain}</Mono></span>
            ) : (
              <span className={s.muted}>{r.hasValue ? T.items.secretMask : T.items.noValue}</span>
            )}
            {canReveal && r.hasValue && (
              plain === undefined ? (
                <Button size="small" type="text" icon={<Eye size={14} aria-hidden />} loading={reveal.isPending}
                  onClick={() => reveal.mutate(r.id)} aria-label={T.itemDetail.reveal} title={T.itemDetail.revealHint} />
              ) : (
                <Button size="small" type="text" icon={<EyeOff size={14} aria-hidden />}
                  onClick={() => setRevealed((p) => { const n = { ...p }; delete n[r.id]; return n; })}
                  aria-label={T.itemDetail.hide} />
              )
            )}
          </HStack>
        );
      },
    },
    { key: "description", title: T.groups.cols.description, render: (_, r) => r.description || msg.common.empty },
    { key: "updatedBy", title: T.items.cols.updatedBy, render: (_, r) => <Person name={r.updatedBy} /> },
    { key: "updatedAt", title: T.items.cols.updatedAt, width: 180, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: T.items.cols.actions,
      width: canWrite ? 160 : 88,
      render: (_, r) => (
        <RowActions
          actions={compact([
            { key: "history", label: T.itemDetail.revisions, onClick: () => navigate(envHref(env, `config/items/${encodeURIComponent(r.id)}`)) },
            canWrite && { key: "edit", label: T.common.edit, onClick: () => setItemDrawer({ item: r }) },
            canWrite && {
              key: "delete",
              label: T.common.delete,
              danger: true,
              onClick: () => void confirmDelete({
                title: T.items.deleteTitle(r.key),
                content: T.items.deleteBody,
                name: r.key,
                okText: T.common.delete,
                onOk: () => removeItem.mutateAsync(r.id),
              }),
            },
          ])}
        />
      ),
    },
  ]);

  const targetLabelId = selectedLabel !== ALL_LABEL && selectedLabel !== DEFAULT_LABEL ? selectedLabel : "";

  return (
    <SplitCard>
      <Pane width="side">
        <div className={s.fileList} role="listbox" aria-label={T.items.group}>
          <div className={s.fileGroup}>{T.items.group}</div>
          <button
            type="button"
            role="option"
            aria-selected={selectedLabel === ALL_LABEL}
            className={[s.fileItem, selectedLabel === ALL_LABEL ? s.fileItemOn : ""].join(" ")}
            onClick={() => list.setFilter("label", undefined)}
          >
            <span className={s.fileName}>{T.items.allGroups}</span>
            <span className={s.fileVer}>{allItems.length}</span>
          </button>
          <button
            type="button"
            role="option"
            aria-selected={selectedLabel === DEFAULT_LABEL}
            className={[s.fileItem, selectedLabel === DEFAULT_LABEL ? s.fileItemOn : ""].join(" ")}
            onClick={() => list.setFilter("label", DEFAULT_LABEL)}
          >
            <span className={s.fileName}>{T.items.defaultGroup}</span>
            <span className={s.fileVer}>{countByLabel.get(DEFAULT_LABEL) ?? 0}</span>
          </button>
          {labelList.map((l) => (
            <button
              key={l.id}
              type="button"
              role="option"
              aria-selected={selectedLabel === l.id}
              className={[s.fileItem, selectedLabel === l.id ? s.fileItemOn : ""].join(" ")}
              onClick={() => list.setFilter("label", l.id)}
              title={l.description || l.name}
            >
              <span className={s.fileName}>{l.name}</span>
              <span className={s.fileVer}>{countByLabel.get(l.id) ?? 0}</span>
            </button>
          ))}
        </div>
        {canWrite && (
          <div className={s.listHead}>
            <Button block icon={<Plus size={16} aria-hidden />} onClick={() => setLabelModal(true)}>
              {T.groups.create}
            </Button>
          </div>
        )}
      </Pane>

      <Pane>
        <Toolbar
          search={{ value: list.q, onChange: list.setQ, placeholder: T.items.search }}
          filtered={list.filtered}
          onReset={list.reset}
          updatedAt={items.dataUpdatedAt}
          onRefresh={() => { void items.refetch(); void labels.refetch(); }}
          refreshing={items.isFetching}
          tools={canWrite && (
            <HStack gap={8}>
              {activeLabelObj && (
                <Button
                  danger
                  icon={<Trash2 size={16} aria-hidden />}
                  onClick={() => void confirmDelete({
                    title: T.groups.deleteTitle(activeLabelObj.name),
                    content: T.groups.deleteBody,
                    name: activeLabelObj.name,
                    okText: T.common.delete,
                    onOk: () => removeLabel.mutateAsync(activeLabelObj.id),
                  })}
                >
                  {T.groups.deleteLabel}
                </Button>
              )}
              <Button icon={<ClipboardPaste size={16} aria-hidden />} onClick={() => setPasteOpen(true)}>
                {T.paste.action}
              </Button>
            </HStack>
          )}
          actions={canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setItemDrawer({})}>
              {T.items.create}
            </Button>
          )}
        />
        <DataTable<ConfigItem>
          columns={columns}
          rowKey={(r) => r.id}
          data={items.data ? paged : undefined}
          query={items}
          total={rows.length}
          page={list.page}
          pageSize={list.pageSize}
          onPageChange={(p, ps) => list.setPage(p, ps)}
          empty={{
            title: T.items.emptyTitle,
            description: T.items.emptyDesc,
            action: canWrite ? <Button type="primary" onClick={() => setItemDrawer({})}>{T.items.create}</Button> : undefined,
          }}
          noMatch={list.filtered && { title: T.items.noMatch, onClear: list.reset }}
          ariaLabel={msg.shell.nav["config.items"]}
        />
      </Pane>

      {canWrite && labelModal && (
        <CreateLabelModal env={env} onClose={() => setLabelModal(false)} />
      )}
      {canWrite && itemDrawer && (
        <ItemDrawer
          env={env}
          labels={labelList}
          defaultLabelId={targetLabelId}
          item={itemDrawer.item}
          onClose={() => setItemDrawer(null)}
        />
      )}
      {canWrite && pasteOpen && (
        <BatchPasteModal
          env={env}
          labelId={targetLabelId}
          labelName={activeLabelObj?.name ?? T.items.defaultGroup}
          existing={allItems.filter((it) => (it.labelId || DEFAULT_LABEL) === (targetLabelId || DEFAULT_LABEL))}
          onClose={() => setPasteOpen(false)}
        />
      )}
    </SplitCard>
  );
}

function CreateLabelModal({ env, onClose }: { env: string; onClose: () => void }) {
  const [form] = Form.useForm<{ name: string; environment?: string; description?: string }>();
  const [dirty, setDirty] = useState(false);
  const targets = useDeployTargets(env);
  const create = useAction(
    (v: { name: string; environment?: string; description?: string }) =>
      configApi.createLabel(env, { name: v.name.trim(), environment: v.environment ?? "", description: (v.description ?? "").trim() }),
    { success: T.groups.created, invalidate: [configKeys.labels(env)], errorToast: false, onSuccess: onClose },
  );
  return (
    <FormModal open title={T.groups.formTitle} onClose={onClose} onSubmit={() => form.submit()}
      submitting={create.isPending} submitText={T.itemForm.create} error={create.error ? errorText(create.error) : undefined} dirty={dirty}>
      <Form form={form} layout="vertical" requiredMark onFinish={(v) => create.mutate(v)} onValuesChange={() => setDirty(true)}>
        <Form.Item name="name" label={T.groups.name} rules={[{ required: true, whitespace: true, message: T.groups.nameRequired }]}>
          <Input maxLength={128} autoFocus />
        </Form.Item>
        <Form.Item name="environment" label={T.groups.environment} extra={T.groups.environmentHint}>
          <Select
            allowClear
            loading={targets.isLoading}
            options={(targets.data?.environments ?? []).map((t) => ({ value: t.slug, label: t.name || t.slug }))}
          />
        </Form.Item>
        <Form.Item name="description" label={T.groups.description}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 4 }} maxLength={512} />
        </Form.Item>
      </Form>
    </FormModal>
  );
}

interface ItemValues {
  labelId?: string;
  key: string;
  sensitive: boolean;
  value: string;
  description?: string;
}

function ItemDrawer({
  env,
  labels,
  defaultLabelId,
  item,
  onClose,
}: {
  env: string;
  labels: ConfigLabel[];
  defaultLabelId: string;
  item?: ConfigItem;
  onClose: () => void;
}) {
  const [form] = Form.useForm<ItemValues>();
  const [dirty, setDirty] = useState(false);
  const sensitive = !!Form.useWatch("sensitive", form);
  const editing = !!item;

  const save = useAction(
    (v: ItemValues) => {
      const body: ConfigItemInput = {
        labelId: v.labelId ?? "",
        key: v.key.trim(),
        sensitive: v.sensitive,
        value: v.sensitive ? "" : (v.value ?? ""),
        secretValue: v.sensitive ? (v.value ?? "") : "",
        description: (v.description ?? "").trim(),
      };
      return item ? configApi.updateItem(env, item.id, body) : configApi.createItem(env, body);
    },
    {
      success: editing ? T.items.saved : T.items.created,
      invalidate: [configKeys.items(env), ...(item ? [configKeys.history(env, item.id)] : [])],
      errorToast: false,
      onSuccess: onClose,
    },
  );

  return (
    <FormDrawer
      open
      title={item ? T.itemForm.editTitle(item.key) : T.itemForm.newTitle}
      onClose={onClose}
      onSubmit={() => form.submit()}
      submitting={save.isPending}
      submitText={editing ? T.itemForm.save : T.itemForm.create}
      error={save.error ? errorText(save.error) : undefined}
      dirty={dirty}
    >
      <Form
        form={form}
        layout="vertical"
        requiredMark
        initialValues={{
          labelId: item ? (item.labelId && item.labelId !== DEFAULT_LABEL ? item.labelId : undefined) : (defaultLabelId || undefined),
          key: item?.key ?? "",
          sensitive: item?.sensitive ?? false,
          value: item?.sensitive ? "" : item?.value ?? "",
          description: item?.description ?? "",
        }}
        onFinish={(v) => save.mutate(v)}
        onValuesChange={() => setDirty(true)}
      >
        <Form.Item name="labelId" label={T.itemForm.group} extra={T.itemForm.groupHint}>
          <Select
            allowClear
            showSearch
            optionFilterProp="label"
            options={labels.map((l) => ({ value: l.id, label: l.name }))}
            placeholder={T.items.defaultGroup}
          />
        </Form.Item>
        <Form.Item name="key" label={T.itemForm.key} rules={[{ required: true, whitespace: true, message: T.itemForm.keyRequired }]}>
          <Input placeholder={T.itemForm.keyPlaceholder} maxLength={256} autoFocus={!editing} spellCheck={false} />
        </Form.Item>
        <Form.Item name="sensitive" label={T.itemForm.sensitive} valuePropName="checked" extra={T.itemForm.sensitiveHint}>
          <Switch />
        </Form.Item>
        <Form.Item name="value" label={T.itemForm.value} extra={sensitive && editing ? T.itemForm.valueKeep : undefined}>
          {sensitive ? (
            <Input.Password maxLength={4096} autoComplete="new-password" placeholder={editing ? T.itemForm.valueKeep : undefined} />
          ) : (
            <Input maxLength={4096} spellCheck={false} />
          )}
        </Form.Item>
        <Form.Item name="description" label={T.itemForm.description}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 4 }} maxLength={1024} />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}

function BatchPasteModal({
  env,
  labelId,
  labelName,
  existing,
  onClose,
}: {
  env: string;
  labelId: string;
  labelName: string;
  existing: ConfigItem[];
  onClose: () => void;
}) {
  const [raw, setRaw] = useState("");
  const [step, setStep] = useState<"input" | "diff">("input");
  const parsed = useMemo(() => parseKeyValueLines(raw), [raw]);

  const byKey = useMemo(() => new Map(existing.map((e) => [e.key, e])), [existing]);
  const plan = useMemo(() => {
    const adds: ParsedKV[] = [];
    const updates: { item: ConfigItem; value: string }[] = [];
    for (const e of parsed.entries) {
      const hit = byKey.get(e.key);
      if (!hit) adds.push(e);
      else if (hit.sensitive || hit.value !== e.value) updates.push({ item: hit, value: e.value });
    }
    return { adds, updates };
  }, [parsed.entries, byKey]);

  const beforeText = useMemo(() => {
    const keys = parsed.entries.map((e) => e.key);
    return keys
      .map((k) => {
        const hit = byKey.get(k);
        if (!hit) return "";
        return `${k}=${hit.sensitive ? T.items.secretMask : hit.value}`;
      })
      .filter(Boolean)
      .join("\n");
  }, [parsed.entries, byKey]);

  const afterText = useMemo(
    () => parsed.entries.map((e) => `${e.key}=${e.value}`).join("\n"),
    [parsed.entries],
  );

  const apply = useAction(
    async () => {
      for (const a of plan.adds) {
        await configApi.createItem(env, {
          labelId,
          key: a.key,
          value: a.value,
          secretValue: "",
          sensitive: false,
          description: "",
        });
      }
      for (const u of plan.updates) {
        await configApi.updateItem(env, u.item.id, {
          labelId: u.item.labelId ?? labelId,
          key: u.item.key,
          sensitive: u.item.sensitive,
          value: u.item.sensitive ? "" : u.value,
          secretValue: u.item.sensitive ? u.value : "",
          description: u.item.description ?? "",
        });
      }
    },
    {
      success: T.paste.applied(plan.adds.length, plan.updates.length),
      invalidate: [configKeys.items(env)],
      errorToast: false,
      onSuccess: onClose,
    },
  );

  const canPreview = parsed.entries.length > 0 && parsed.badLines.length === 0;
  const totalChanges = plan.adds.length + plan.updates.length;

  return (
    <FormModal
      open
      width={720}
      title={T.paste.title(labelName)}
      onClose={onClose}
      onSubmit={() => {
        if (step === "input") {
          if (canPreview) setStep("diff");
        } else if (totalChanges > 0) {
          apply.mutate();
        } else {
          onClose();
        }
      }}
      submitting={apply.isPending}
      submitText={step === "input" ? T.paste.preview : T.paste.confirm(totalChanges)}
      error={apply.error ? errorText(apply.error) : undefined}
      dirty={raw.trim().length > 0}
    >
      <VStack gap={12}>
        {step === "input" ? (
          <>
            <Notice type="info">{T.paste.hint}</Notice>
            <Input.TextArea
              value={raw}
              onChange={(e) => setRaw(e.target.value)}
              rows={10}
              placeholder={T.paste.placeholder}
              spellCheck={false}
            />
            {parsed.badLines.length > 0 && (
              <Notice type="warning">{T.paste.badLines(parsed.badLines.join(", "))}</Notice>
            )}
          </>
        ) : (
          <>
            <HStack gap={12}>
              <Notice type="info">{T.paste.summary(plan.adds.length, plan.updates.length)}</Notice>
              <Button onClick={() => setStep("input")} disabled={apply.isPending}>{T.paste.backEdit}</Button>
            </HStack>
            <DiffViewer before={beforeText} after={afterText} language="text" />
          </>
        )}
      </VStack>
    </FormModal>
  );
}
