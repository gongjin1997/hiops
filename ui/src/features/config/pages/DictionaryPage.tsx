// 数据字典（DESIGN.md 7.10，P2）：左栏字典空间（平台、交付）和分类，右栏是选中分类的字典项。
// 平台空间的分类是 parentCode 为 0 的项，子项用 parentCode 指向分类编码；交付空间的子项用 parentId 指向分类。
// 高危脚本规则在平台空间的 script_risk_patterns 分类里维护，改动前提示影响范围。地址：config/dictionary?space=&category=
import { useMemo, useState } from "react";
import { useSearchParams } from "react-router";
import { Button, Form, Input, InputNumber, Segmented } from "antd";
import { FolderTree, Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { Grid } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { BlockState } from "@/components/States/States";
import { useListState } from "@/lib/list";
import { useAction, errorText } from "@/lib/query/action";
import { configKeys, dictApi, useDictionary, type DictInput, type DictItem, type DictSpace } from "../api";
import { compact, useDeleteConfirm, useEnvAccess } from "../util";
import s from "../config.module.css";

const D = msg.config.dictionary;
const RISK_CATEGORY = "script_risk_patterns";

const isRoot = (it: DictItem) => (it.namespace === "platform" ? it.parentCode === "0" : it.parentId === "0");
const childOf = (it: DictItem, cat: DictItem) => (cat.namespace === "platform" ? it.parentCode === cat.code && it.id !== cat.id : it.parentId === cat.id);

export function DictionaryPage() {
  const { env, can } = useEnvAccess();
  const [sp, setSp] = useSearchParams();
  const space: DictSpace = sp.get("space") === "delivery" ? "delivery" : "platform";
  const catId = sp.get("category") ?? "";
  const dict = useDictionary(env, space);
  const list = useListState({ prefix: "" });
  const [catModal, setCatModal] = useState(false);
  const [itemDrawer, setItemDrawer] = useState<{ item?: DictItem } | null>(null);
  const confirmDelete = useDeleteConfirm();
  const canWrite = can("config.dictionary:write");

  const all = useMemo(() => dict.data?.items ?? [], [dict.data]);
  const categories = useMemo(() => all.filter(isRoot).sort((a, b) => a.code.localeCompare(b.code)), [all]);
  const category = categories.find((c) => c.id === catId) ?? categories[0];
  const children = useMemo(() => {
    if (!category) return [];
    const kw = list.q.toLowerCase();
    return all
      .filter((it) => childOf(it, category))
      .filter((it) => !kw || it.code.toLowerCase().includes(kw) || it.name.toLowerCase().includes(kw) || (it.value ?? "").toLowerCase().includes(kw));
  }, [all, category, list.q]);
  const countOf = (cat: DictItem) => all.filter((it) => childOf(it, cat)).length;

  const setParam = (k: string, v: string | undefined) =>
    setSp((p) => {
      if (v) p.set(k, v);
      else p.delete(k);
      if (k === "space") p.delete("category");
      p.delete("q");
      p.delete("page");
      return p;
    }, { replace: true });

  const remove = useAction((id: string) => dictApi.remove(env, id), { success: D.deleted, invalidate: [configKeys.dictionary(env, space)], errorToast: false });

  const columns = compact<Column<DictItem>>([
    { key: "code", title: D.cols.code, render: (_, r) => <Mono>{r.code}</Mono> },
    { key: "name", title: D.cols.name, render: (_, r) => r.name || msg.common.empty },
    { key: "value", title: D.cols.value, render: (_, r) => (r.value ? <span className={s.preview}><Mono>{r.value}</Mono></span> : msg.common.empty) },
    { key: "description", title: D.cols.description, render: (_, r) => r.description || msg.common.empty },
    {
      key: "ext", title: D.cols.ext,
      render: (_, r) => {
        const ext = [r.extValue2, r.extValue3, r.extValue4].filter(Boolean);
        return ext.length ? <Mono>{ext.join(msg.common.listSep)}</Mono> : msg.common.empty;
      },
    },
    { key: "order", title: D.cols.order, width: 80, render: (_, r) => r.orderNum ?? msg.common.empty },
    canWrite && {
      key: "ops", title: D.cols.actions, width: 120,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "edit", label: msg.common.edit, onClick: () => setItemDrawer({ item: r }) },
            {
              key: "delete", label: msg.common.delete, danger: true,
              onClick: () => void confirmDelete({ title: D.deleteTitle(r.code), content: D.deleteBody, name: r.code, okText: msg.common.delete, onOk: () => remove.mutateAsync(r.id) }),
            },
          ]}
        />
      ),
    },
  ]);

  const risk = category?.code === RISK_CATEGORY;
  const catCount = category ? countOf(category) : 0;

  return (
    <SplitCard>
      <Pane width="side">
        <div className={s.listHead}>
          <Segmented
            block
            value={space}
            onChange={(v) => setParam("space", v === "delivery" ? "delivery" : undefined)}
            options={(["platform", "delivery"] as const).map((k) => ({ value: k, label: D.spaces[k] }))}
            aria-label={D.spaceLabel}
          />
        </div>
        <div className={s.fileList} role="listbox" aria-label={D.categories}>
          <div className={s.fileGroup}>{D.categories}</div>
          {categories.map((c) => (
            <button key={c.id} type="button" role="option" aria-selected={c.id === category?.id}
              className={[s.fileItem, c.id === category?.id ? s.fileItemOn : ""].join(" ")} onClick={() => setParam("category", c.id)}
              title={c.code}>
              <span className={s.fileName}>{c.name || c.code}</span>
              <span className={s.fileVer}>{countOf(c)}</span>
            </button>
          ))}
          {!dict.isLoading && categories.length === 0 && <div className={s.fileGroup}>{D.categoryEmpty}</div>}
        </div>
        {canWrite && (
          <div className={s.listHead}>
            <Button block icon={<Plus size={16} aria-hidden />} onClick={() => setCatModal(true)}>{D.createCategory}</Button>
          </div>
        )}
      </Pane>
      <Pane>
        {category ? (
          <>
            <Toolbar
              search={{ value: list.q, onChange: list.setQ, placeholder: D.search }}
              filtered={list.filtered}
              onReset={list.reset}
              updatedAt={dict.dataUpdatedAt}
              onRefresh={() => void dict.refetch()}
              refreshing={dict.isFetching}
              tools={canWrite && (
                <Button
                  danger
                  disabled={catCount > 0}
                  title={catCount > 0 ? D.deleteCategoryBody : undefined}
                  onClick={() => void confirmDelete({ title: D.deleteCategoryTitle(category.code), content: D.deleteCategoryBody, name: category.code, okText: msg.common.delete, onOk: () => remove.mutateAsync(category.id).then(() => setParam("category", undefined)) })}
                >
                  {msg.common.delete}
                </Button>
              )}
              actions={canWrite && <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setItemDrawer({})}>{D.createItem}</Button>}
            />
            {risk && <div className={s.listHead}><Notice type="warning">{D.riskNotice}</Notice></div>}
            <DataTable<DictItem>
              columns={columns}
              rowKey={(r) => r.id}
              data={dict.data ? children.slice((list.page - 1) * list.pageSize, list.page * list.pageSize) : undefined}
              query={dict}
              total={children.length}
              page={list.page}
              pageSize={list.pageSize}
              onPageChange={(p, ps) => list.setPage(p, ps)}
              empty={{ title: D.emptyTitle, action: canWrite ? <Button type="primary" onClick={() => setItemDrawer({})}>{D.createItem}</Button> : undefined }}
              noMatch={list.filtered && { title: D.noMatch, onClear: list.reset }}
              ariaLabel={category.name || category.code}
            />
          </>
        ) : (
          <BlockState icon={<FolderTree size={40} strokeWidth={1.2} aria-hidden />} title={dict.isLoading ? msg.common.loading : D.pickCategory} />
        )}
      </Pane>
      {catModal && <CategoryModal env={env} space={space} onClose={() => setCatModal(false)} onCreated={(c) => { setCatModal(false); setParam("category", c.id); }} />}
      {itemDrawer && category && (
        <ItemDrawer env={env} space={space} category={category} item={itemDrawer.item} risk={risk} onClose={() => setItemDrawer(null)} />
      )}
    </SplitCard>
  );
}

function CategoryModal({ env, space, onClose, onCreated }: { env: string; space: DictSpace; onClose: () => void; onCreated: (c: DictItem) => void }) {
  const [form] = Form.useForm<{ code: string; name: string; description?: string }>();
  const [dirty, setDirty] = useState(false);
  const save = useAction(
    (v: { code: string; name: string; description?: string }) =>
      dictApi.create(env, { namespace: space, parentId: "0", parentCode: "0", type: space === "delivery" ? "text" : "", code: v.code.trim(), name: v.name.trim(), description: v.description?.trim() || undefined }),
    { success: D.saved, invalidate: [configKeys.dictionary(env, space)], errorToast: false, onSuccess: onCreated },
  );
  return (
    <FormModal open title={D.formCategory} onClose={onClose} onSubmit={() => form.submit()} submitting={save.isPending} submitText={msg.config.itemForm.create}
      error={save.error ? errorText(save.error) : undefined} dirty={dirty}>
      <Form form={form} layout="vertical" requiredMark onFinish={(v) => save.mutate(v)} onValuesChange={() => setDirty(true)}>
        <Form.Item name="code" label={D.code} rules={[{ required: true, whitespace: true, message: D.codeRequired }]}>
          <Input maxLength={128} autoFocus spellCheck={false} />
        </Form.Item>
        <Form.Item name="name" label={D.name} rules={[{ required: true, whitespace: true }]}>
          <Input maxLength={128} />
        </Form.Item>
        <Form.Item name="description" label={D.description}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 4 }} maxLength={512} />
        </Form.Item>
      </Form>
    </FormModal>
  );
}

interface ItemValues {
  code: string;
  name?: string;
  value?: string;
  description?: string;
  orderNum?: number;
  extValue2?: string;
  extValue3?: string;
  extValue4?: string;
}

function ItemDrawer({ env, space, category, item, risk, onClose }: { env: string; space: DictSpace; category: DictItem; item?: DictItem; risk: boolean; onClose: () => void }) {
  const [form] = Form.useForm<ItemValues>();
  const [dirty, setDirty] = useState(false);
  const save = useAction(
    (v: ItemValues) => {
      const body: DictInput = {
        namespace: space,
        parentId: space === "delivery" ? category.id : "0",
        parentCode: space === "delivery" ? category.id : category.code,
        type: item?.type ?? (space === "delivery" ? "text" : ""),
        code: v.code.trim(),
        name: (v.name ?? "").trim(),
        value: v.value ?? "",
        orderNum: v.orderNum ?? undefined,
        description: v.description ?? "",
        extValue2: v.extValue2 ?? "",
        extValue3: v.extValue3 ?? "",
        extValue4: v.extValue4 ?? "",
      };
      return item ? dictApi.update(env, item.id, body) : dictApi.create(env, body);
    },
    { success: D.saved, invalidate: [configKeys.dictionary(env, space)], errorToast: false, onSuccess: onClose },
  );
  return (
    <FormDrawer open title={item ? D.formEdit(item.code) : D.formItem} onClose={onClose} onSubmit={() => form.submit()} submitting={save.isPending}
      error={save.error ? errorText(save.error) : undefined} dirty={dirty}>
      {risk && <Notice type="warning">{D.riskNotice}</Notice>}
      <Form form={form} layout="vertical" requiredMark onFinish={(v) => save.mutate(v)} onValuesChange={() => setDirty(true)}
        initialValues={item ? { code: item.code, name: item.name, value: item.value, description: item.description, orderNum: item.orderNum, extValue2: item.extValue2, extValue3: item.extValue3, extValue4: item.extValue4 } : {}}>
        <Grid cols={2}>
          <Form.Item name="code" label={D.code} rules={[{ required: true, whitespace: true, message: D.codeRequired }]}>
            <Input maxLength={512} autoFocus={!item} spellCheck={false} />
          </Form.Item>
          <Form.Item name="name" label={D.name}>
            <Input maxLength={512} />
          </Form.Item>
        </Grid>
        <Form.Item name="value" label={D.value}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 8 }} spellCheck={false} />
        </Form.Item>
        <Form.Item name="description" label={D.description}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 5 }} />
        </Form.Item>
        <Grid cols={2}>
          <Form.Item name="orderNum" label={D.orderNum}>
            <InputNumber min={0} max={100000} precision={0} />
          </Form.Item>
          <Form.Item name="extValue2" label={D.ext(2)}>
            <Input />
          </Form.Item>
          <Form.Item name="extValue3" label={D.ext(3)}>
            <Input />
          </Form.Item>
          <Form.Item name="extValue4" label={D.ext(4)}>
            <Input />
          </Form.Item>
        </Grid>
      </Form>
    </FormDrawer>
  );
}
