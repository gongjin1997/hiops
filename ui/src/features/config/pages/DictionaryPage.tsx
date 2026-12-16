// 数据字典（DESIGN.md 7.10，P2）：左栏字典空间（平台、交付）和分类，右栏是选中分类的字典项。
// 平台空间的分类是 parentCode 为 0 的项，子项用 parentCode 指向分类编码；交付空间的子项用 parentId 指向分类。
// 高危脚本规则在平台空间的 script_risk_patterns 分类里维护，改动前提示影响范围。地址：config/dictionary?space=&category=
import { useMemo, useState } from "react";
import { useSearchParams } from "react-router";
import { Button, Form, Input, InputNumber, Segmented } from "antd";
import { FolderTree, Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { SideList } from "@/components/SideList/SideList";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { Grid, HStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { BlockState, ErrorState, ForbiddenState } from "@/components/States/States";
import { useListState } from "@/lib/list";
import { useAction, errorText } from "@/lib/query/action";
import { configKeys, dictApi, useDictionary, type DictInput, type DictItem } from "../api";
import { useRequiredEnvId } from "@/lib/env";
import { compact, useDeleteConfirm } from "../util";
import { Workbook } from "../dictionary/Workbook";
import { useAccess, check, type Access } from "../dictionary/access";
import { hierarchy } from "../dictionary/model";
import L from "../dictionary/messages.json";
import s from "../config.module.css";

const D = msg.config.dictionary;
const RISK_CATEGORY = "script_risk_patterns";

export function DictionaryPage() {
  const env = useRequiredEnvId();
  const [sp] = useSearchParams();
  const scope = useAccess(env, sp.get("space") === "delivery" ? "delivery" : "platform");
  if (!scope) return <ForbiddenState />;
  return <ConfirmProvider key={scope.key}><Directory scope={scope} /></ConfirmProvider>;
}

function Directory({ scope }: { scope: Access }) {
  const { env, space } = scope;
  const [sp, setSp] = useSearchParams();
  const catId = sp.get("category") ?? "";
  const dict = useDictionary(scope);
  const list = useListState({ filterKeys: ["entry"] });
  const [catModal, setCatModal] = useState(false);
  const [itemDrawer, setItemDrawer] = useState<{ parent: string; item?: DictItem } | null>(null);
  const confirmDelete = useDeleteConfirm();
  const ready = dict.isSuccess && !dict.isFetching;
  const canWrite = ready && scope.write;

  const all = useMemo(() => dict.isError ? [] : dict.data?.items ?? [], [dict.data, dict.isError]);
  const tree = useMemo(() => hierarchy(all), [all]);
  const categories = tree.roots;
  const category = catId ? all.find(c => c.id === catId) : categories[0];
  const branch = tree.branch(category);
  const parent = branch[1];
  const children = useMemo(() => {
    if (!category) return [];
    const kw = list.q.toLowerCase();
    return tree.children(category).filter(it => (!list.filters.entry || it.id === list.filters.entry) &&
      (!kw || it.code.toLowerCase().includes(kw) || it.name.toLowerCase().includes(kw) || (it.value ?? "").toLowerCase().includes(kw)));
  }, [tree, category, list.q, list.filters.entry]);
  const countOf = (cat: DictItem) => tree.children(cat).length;
  const locate = (id: string) => {
    const row = all.find(r => r.id === id);
    if (!row) return;
    const owner = tree.parent(row);
    setSp(p => {
      p.set("category", owner?.id ?? id);
      if (owner) p.set("entry", id);
      else p.delete("entry");
      p.delete("q");
      p.delete("page");
      return p;
    }, { replace: true });
  };

  const setParam = (k: string, v: string | undefined) =>
    setSp((p) => {
      if (v) p.set(k, v);
      else p.delete(k);
      if (k === "space") p.delete("category");
      p.delete("entry");
      p.delete("q");
      p.delete("page");
      return p;
    }, { replace: true });

  const remove = useAction((id: string) => {
    check(scope, undefined, true);
    return dictApi.remove(env, id);
  }, { success: D.deleted, invalidate: [configKeys.dictionary(env, space)], errorToast: false });

  const columns = compact<Column<DictItem>>([
    { key: "code", title: D.cols.code, render: (_, r) => countOf(r) && !branch.includes(r)
      ? <Button type="link" onClick={() => setParam("category", r.id)}>{r.code} · {L.nested} {countOf(r)}</Button>
      : <Mono>{r.code}</Mono> },
    { key: "encrypted", title: L.fields.encrypted, priority: 1, width: 108, render: (_, r) => r.encrypted ? L.yes : L.no },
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
      key: "ops", title: D.cols.actions, width: 143,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "edit", label: msg.common.edit, onClick: () => setItemDrawer({ parent: category!.id, item: r }) },
            {
              key: "delete", label: msg.common.delete, danger: true, disabled: countOf(r) > 0, disabledReason: D.deleteCategoryBlocked(countOf(r)),
              onClick: () => void confirmDelete({ title: D.deleteTitle(r.code), content: risk ? D.riskNotice + D.deleteBody : D.deleteBody, name: r.code, okText: msg.common.delete, onOk: () => remove.mutateAsync(r.id) }),
            },
          ]}
        />
      ),
    },
  ]);

  const risk = space === "platform" && branch.some(c => c.code === RISK_CATEGORY);

  return (
    <SplitCard>
      <Pane width="side">
        <SideList
          label={D.categories}
          head={
            <Segmented
              block
              value={space}
              onChange={(v) => setParam("space", v === "delivery" ? "delivery" : undefined)}
              options={(["platform", "delivery"] as const).map((k) => ({ value: k, label: D.spaces[k] }))}
              aria-label={D.spaceLabel}
            />
          }
          groups={[{
            label: D.categories,
            items: categories.map((c) => {
              const n = countOf(c);
              return {
                key: c.id,
                label: c.name || c.code,
                hint: c.name ? c.code : undefined,
                count: n,
                title: c.code,
                menu: canWrite
                  ? [{
                      key: "delete",
                      label: D.deleteCategory,
                      danger: true,
                      disabled: n > 0,
                      disabledReason: D.deleteCategoryBlocked(n),
                      onClick: () => void confirmDelete({ title: D.deleteCategoryTitle(c.code), content: space === "platform" && c.code === RISK_CATEGORY ? D.riskNotice + D.deleteCategoryBody : D.deleteCategoryBody, name: c.code, okText: msg.common.delete, onOk: () => remove.mutateAsync(c.id).then(() => { if (scope.current()) setParam("category", undefined); }) }),
                    }]
                  : undefined,
              };
            }),
          }]}
          selected={branch.at(-1)?.id}
          onSelect={(k) => setParam("category", k)}
          empty={dict.isLoading ? undefined : D.categoryEmpty}
          create={canWrite ? { label: D.createCategory, onClick: () => setCatModal(true) } : undefined}
        />
      </Pane>
      <Pane>
        <Toolbar
          search={category && !list.filters.entry ? { value: list.q, onChange: list.setQ, placeholder: D.search, width: 200 } : undefined}
          filtered={list.filtered}
          onReset={list.reset}
          updatedAt={dict.dataUpdatedAt}
          onRefresh={() => void dict.refetch()}
          refreshing={dict.isFetching}
          actions={<HStack>
            <Workbook access={scope} disabled={!ready} locate={locate}
              reload={async () => {
                const result = await dict.refetch({ throwOnError: true });
                return result.data?.items ?? [];
              }} />
            {category && canWrite && <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setItemDrawer({ parent: category.id })}>{D.createItem}</Button>}
          </HStack>}
        />
        {dict.isError ? <ErrorState error={dict.error} onRetry={() => void dict.refetch()} /> : category ? (
          <>
            {parent && <div className={s.listHead}><HStack>
              <Button onClick={() => setParam("category", parent.id)}>{L.back}</Button>
              {L.current} · {category.name || category.code}
            </HStack></div>}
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
              empty={{ title: D.emptyTitle, action: canWrite ? <Button type="primary" onClick={() => setItemDrawer({ parent: category.id })}>{D.createItem}</Button> : undefined }}
              noMatch={list.filtered && { title: D.noMatch, onClear: list.reset }}
              ariaLabel={category.name || category.code}
            />
          </>
        ) : (
          <BlockState icon={<FolderTree size={40} strokeWidth={1.2} aria-hidden />} title={dict.isLoading ? L.reading : catId ? L.missing : D.pickCategory} />
        )}
      </Pane>
      {catModal && scope.write && <CategoryModal access={scope} onClose={() => setCatModal(false)} onCreated={(c) => { if (scope.current()) { setCatModal(false); setParam("category", c.id); } }} />}
      {itemDrawer && category && itemDrawer.parent === category.id && (
        <ItemDrawer key={category.id} access={scope} category={category} item={itemDrawer.item} risk={risk} onClose={() => setItemDrawer(null)} />
      )}
    </SplitCard>
  );
}

function CategoryModal({ access, onClose, onCreated }: { access: Access; onClose: () => void; onCreated: (c: DictItem) => void }) {
  const { env, space } = access;
  const [form] = Form.useForm<{ code: string; name: string; description?: string }>();
  const [dirty, setDirty] = useState(false);
  const save = useAction(
    (v: { code: string; name: string; description?: string }) => {
      check(access, undefined, true);
      return dictApi.create(env, { namespace: space, parentId: "0", parentCode: "0", type: space === "delivery" ? "text" : "", code: v.code.trim(), name: v.name.trim(), description: v.description?.trim() || undefined });
    },
    { success: D.saved, invalidate: [configKeys.dictionary(env, space)], errorToast: false, onSuccess: onCreated },
  );
  return (
    <FormModal open title={D.formCategory} onClose={onClose} onSubmit={() => form.submit()} submitting={save.isPending} submitText={msg.config.itemForm.create}
      error={save.error ? errorText(save.error) : undefined} dirty={dirty}>
      <Form form={form} layout="vertical" onFinish={(v) => save.mutate(v)} onValuesChange={() => setDirty(true)}>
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

function ItemDrawer({ access, category, item, risk, onClose }: { access: Access; category: DictItem; item?: DictItem; risk: boolean; onClose: () => void }) {
  const { env, space } = access;
  const [form] = Form.useForm<ItemValues>();
  const [dirty, setDirty] = useState(false);
  const save = useAction(
    (v: ItemValues) => {
      check(access, undefined, true);
      const body: DictInput = {
        namespace: space,
        parentId: space === "delivery" ? category.id : "0",
        parentCode: space === "delivery" ? category.id : category.code,
        type: item?.type ?? (space === "delivery" ? "text" : ""),
        code: v.code.trim(),
        name: (v.name ?? "").trim(),
        orderNum: v.orderNum ?? undefined,
        ...(!item?.encrypted && {
          value: v.value ?? "", description: v.description ?? "",
          extValue2: v.extValue2 ?? "", extValue3: v.extValue3 ?? "", extValue4: v.extValue4 ?? "",
        }),
      };
      return item ? dictApi.update(env, item.id, body) : dictApi.create(env, body);
    },
    { success: D.saved, invalidate: [configKeys.dictionary(env, space)], errorToast: false, onSuccess: onClose },
  );
  return (
    <FormDrawer open title={item ? D.formEdit(item.code) : D.formItem} onClose={onClose} onSubmit={() => form.submit()} submitting={save.isPending}
      error={save.error ? errorText(save.error) : undefined} dirty={dirty}>
      {risk && <Notice type="warning">{D.riskNotice}</Notice>}
      <Form form={form} layout="vertical" onFinish={(v) => save.mutate(v)} onValuesChange={() => setDirty(true)}
        initialValues={item ? { code: item.code, name: item.name, value: item.value, description: item.description, orderNum: item.orderNum, extValue2: item.extValue2, extValue3: item.extValue3, extValue4: item.extValue4 } : {}}>
        <Grid cols={2}>
          <Form.Item name="code" label={D.code} rules={[{ required: true, whitespace: true, message: D.codeRequired }]}>
            <Input maxLength={512} autoFocus={!item} spellCheck={false} />
          </Form.Item>
          <Form.Item name="name" label={D.name}>
            <Input maxLength={512} />
          </Form.Item>
        </Grid>
        {item?.encrypted ? <Notice>{L.protected}</Notice> : <>
        <Form.Item name="value" label={D.value}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 8 }} spellCheck={false} />
        </Form.Item>
        <Form.Item name="description" label={D.description}>
          <Input.TextArea autoSize={{ minRows: 2, maxRows: 5 }} />
        </Form.Item>
        </>}
        <Grid cols={2}>
          <Form.Item name="orderNum" label={D.orderNum}>
            <InputNumber min={0} max={100000} precision={0} />
          </Form.Item>
          {!item?.encrypted && <>
          <Form.Item name="extValue2" label={D.ext(2)}>
            <Input />
          </Form.Item>
          <Form.Item name="extValue3" label={D.ext(3)}>
            <Input />
          </Form.Item>
          <Form.Item name="extValue4" label={D.ext(4)}>
            <Input />
          </Form.Item>
          </>}
        </Grid>
      </Form>
    </FormDrawer>
  );
}
