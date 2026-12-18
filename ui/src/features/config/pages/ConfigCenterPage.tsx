// 配置中心（docs/design/页面设计.md 7.10、F14、R1）：按标签分组的键值配置。
// 左栏标签列表；右栏是所选标签的键值表格（键等宽、值、敏感值只写不读、说明）。新建和编辑是盖在列表上的对话框
// （config/items/new、config/items/{id}/edit，DESIGN.md 5.14）；支持“批量粘贴”（每行 键=值 解析进表格，
// 保存前以 DiffViewer 展示差异），不提供整段代码编辑（D26）。
import { useMemo, useState } from "react";
import { useLocation } from "react-router";
import { Button, Form, Input, Select, Flex, Tag } from "antd";
import { ClipboardPaste, Eye, EyeOff, Plus } from "lucide-react";
import type { ConfigLabelCreateRequest } from "@/api/schema";
import { msg } from "@/i18n";
import { DiffViewer } from "@/components/Code/Code";
import { envHref } from "@/lib/env";
import { formatActorName } from "@/lib/format";
import { useListState } from "@/lib/list";
import { useAction, errorText } from "@/lib/query/action";
import {
  configApi,
  configKeys,
  useConfigItems,
  useConfigLabels,
  useDeployTargets,
  type ConfigItem,
} from "../api";
import { labelBody, useCatalogEditor, useCatalogSave } from "../catalogForms";
import F from "../catalogMessages.json";
import { compact, parseKeyValueLines, useDeleteConfirm, useEnvAccess, type ParsedKV } from "../util";
import s from "../config.module.css";
import { ConfirmProvider, DataTable, FormModal, Mono, NameLink, Notice, Person, RowActions, SideList, SplitPanel, Time, TIME_WIDTH, useOpenOverlay, type Column } from "@/foundation";

const T = msg.config;
const ALL_LABEL = "__all__";
const DEFAULT_LABEL = "default";

export function ConfigCenterPage() {
  const { env, can } = useEnvAccess();
  const location = useLocation();
  const open = useOpenOverlay();
  const list = useListState({ filterKeys: ["label"] });
  const labels = useConfigLabels(env);
  const items = useConfigItems(env);
  const confirmDelete = useDeleteConfirm();
  const label = useCatalogEditor<true>(env, "config.item:write");
  const [pasteOpen, setPasteOpen] = useState(false);
  const [revealed, setRevealed] = useState<Record<string, string>>({});

  const canWrite = can("config.item:write");
  const canReveal = can("config.item:reveal");
  const selectedLabel = list.filters.label || ALL_LABEL;
  // 对话框盖在列表上；新建带上列表的查询参数，所选标签就是新配置项的标签
  const createItem = () => open({ pathname: envHref(env, "config/items/new"), search: location.search });
  const editItem = (r: ConfigItem) => open(envHref(env, `config/items/${encodeURIComponent(r.id)}/edit`));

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
      width: 176,
      ellipsis: true,
      render: (_, r) => (
        <NameLink to={envHref(env, `config/items/${encodeURIComponent(r.id)}`)}>
          <Mono>{r.key}</Mono>
        </NameLink>
      ),
    },
    selectedLabel === ALL_LABEL && {
      key: "group",
      title: T.items.cols.group,
      width: 112,
      defaultHidden: true,
      render: (_, r) => labelName(r.labelId),
    },
    {
      // 值列不定宽，吃掉剩下的宽度；放不下的省略，悬停看全文（DESIGN.md 5.6）
      key: "value",
      title: T.items.cols.value,
      render: (_, r) => {
        if (!r.sensitive) {
          return <span title={r.value}><Mono>{r.value || msg.common.empty}</Mono></span>;
        }
        const plain = revealed[r.id];
        return (
          <Flex align="center" gap={8}>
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
          </Flex>
        );
      },
    },
    { key: "description", title: T.groups.cols.description, width: 160, defaultHidden: true, render: (_, r) => r.description || msg.common.empty },
    { key: "updatedBy", title: T.items.cols.updatedBy, width: 116, defaultHidden: true, render: (_, r) => <Person name={formatActorName(r.updatedBy)} /> },
    { key: "updatedAt", title: T.items.cols.updatedAt, width: TIME_WIDTH, defaultHidden: true, render: (_, r) => <Time value={r.updatedAt} /> },
    // 修订历史在详情里（键就是详情链接）；没有写权限时整列不显示（DESIGN.md 5.6）
    canWrite && {
      key: "ops",
      title: T.items.cols.actions,
      width: 120,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "edit", label: T.common.edit, onClick: () => editItem(r) },
            {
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
          ]}
        />
      ),
    },
  ]);

  const targetLabelId = selectedLabel !== ALL_LABEL && selectedLabel !== DEFAULT_LABEL ? selectedLabel : "";

  return (
    <>
      <SplitPanel
        side={<SideList
          label={T.items.group}
          groups={[
            {
              label: T.items.group,
              items: [
                { key: ALL_LABEL, label: T.items.allGroups, count: allItems.length },
                { key: DEFAULT_LABEL, label: T.items.defaultGroup, count: countByLabel.get(DEFAULT_LABEL) ?? 0 },
                ...labelList.map((l) => ({
                  key: l.id,
                  label: l.name,
                  count: countByLabel.get(l.id) ?? 0,
                  title: l.description || l.name,
                  menu: canWrite
                    ? [{
                        key: "delete",
                        label: T.groups.deleteLabel,
                        danger: true,
                        onClick: () => void confirmDelete({
                          title: T.groups.deleteTitle(l.name),
                          content: T.groups.deleteBody,
                          name: l.name,
                          okText: T.common.delete,
                          onOk: () => removeLabel.mutateAsync(l.id),
                        }),
                      }]
                    : undefined,
                })),
              ],
            },
          ]}
          selected={selectedLabel}
          onSelect={(k) => list.setFilter("label", k === ALL_LABEL ? undefined : k)}
          create={label.allowed ? { label: T.groups.create, onClick: () => label.show(true) } : undefined}
        />}
      >
        <DataTable<ConfigItem>
          id="config.items"
          variant="bare"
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
            action: canWrite ? <Button type="primary" onClick={createItem}>{T.items.create}</Button> : undefined,
          }}
          noMatch={list.filtered && { title: T.items.noMatch, onClear: list.reset }}
          ariaLabel={msg.shell.nav["config.items"]}
          toolbar={{
            search: { value: list.q, onChange: list.setQ, placeholder: T.items.search },
            filtered: list.filtered,
            onReset: list.reset,
            updatedAt: items.dataUpdatedAt,
            onRefresh: () => { void items.refetch(); void labels.refetch(); },
            refreshing: items.isFetching,
            actions: canWrite && (
              <Flex align="center" gap={8}>
                <Button icon={<ClipboardPaste size={16} aria-hidden />} onClick={() => setPasteOpen(true)}>
                  {T.paste.action}
                </Button>
                <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={createItem}>
                  {T.items.create}
                </Button>
              </Flex>
            ),
          }}
        />
      </SplitPanel>
      {label.current && (
        <ConfirmProvider><CreateLabelModal env={env} onClose={label.close} /></ConfirmProvider>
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
    </>
  );
}

function CreateLabelModal({ env, onClose }: { env: string; onClose: () => void }) {
  const [form] = Form.useForm<ConfigLabelCreateRequest>();
  const targets = useDeployTargets(env);
  const write = useCatalogSave({
    form, editable: ["name", "environment", "description"], save: v => configApi.createLabel(env, labelBody(v)),
    queryKey: configKeys.labels(env), success: T.groups.created, onClose,
  });
  return (
    <FormModal open title={T.groups.formTitle} submitText={T.itemForm.create} {...write.modal}>
      <Form layout="vertical" {...write.formProps}>
        <Form.Item name="name" label={T.groups.name} rules={[{ required: true, whitespace: true, message: T.groups.nameRequired }]}>
          <Input maxLength={128} autoFocus onPressEnter={write.enter} />
        </Form.Item>
        <Form.Item name="environment" label={T.groups.environment}
          extra={write.hasError("environment") ? undefined : targets.error ? F.targetError : T.groups.environmentHint}>
          <Select
            allowClear
            loading={targets.isLoading}
            options={(targets.data?.environments ?? []).flatMap(t =>
              typeof t.slug === "string" && t.slug ? [{ value: t.slug, label: t.name || t.slug }] : [])}
          />
        </Form.Item>
        <Form.Item name="description" label={T.groups.description}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 4 }} maxLength={512} />
        </Form.Item>
      </Form>
    </FormModal>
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
      width={800}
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
      <Flex vertical gap={12}>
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
            <Flex wrap align="center" gap={12}>
              <Notice type="info">{T.paste.summary(plan.adds.length, plan.updates.length)}</Notice>
              <Button onClick={() => setStep("input")} disabled={apply.isPending}>{T.paste.backEdit}</Button>
            </Flex>
            <DiffViewer before={beforeText} after={afterText} language="text" />
          </>
        )}
      </Flex>
    </FormModal>
  );
}
