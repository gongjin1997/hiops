// 配置项的新建与编辑（DESIGN.md 7.10、F14、R1）：config/items/new、config/items/{id}/edit。
// 不提供代码编辑器；普通值用单行输入，敏感值用密码框且只写不读。
import { useEffect, useMemo, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { Button, Form, Input, Select, Switch } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { AsideSection, FormColumns, useUnsavedGuard } from "@/components/Overlay/Forms";
import { ObjectGone } from "@/components/Guard/Guard";
import { PageState } from "@/components/States/States";
import { Mono } from "@/components/Display/Display";
import { envHref } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { useAction, errorText } from "@/lib/query/action";
import { configApi, configKeys, useConfigItemHistory, useConfigItems, useConfigLabels, type ConfigItemInput } from "../api";
import { useEnvAccess } from "../util";

const T = msg.config;

interface Values {
  labelId?: string;
  key: string;
  sensitive: boolean;
  value: string;
  description?: string;
}

export function ConfigItemFormPage() {
  const { id } = useParams();
  const { env } = useEnvAccess();
  const items = useConfigItems(env);
  const editing = !!id;
  const current = useMemo(() => items.data?.items.find((it) => it.id === id), [items.data, id]);
  if (editing && items.isLoading) return null;
  if (editing && items.error) return <PageState kind="error" description={errorText(items.error)} />;
  if (editing && !current) return <ObjectGone what={T.itemDetail.gone} listLabel={T.itemDetail.backList} listTo={envHref(env, "config/items")} />;
  return <ItemForm key={id ?? "new"} env={env} id={id} initial={current} />;
}

function ItemForm({ env, id, initial }: { env: string; id?: string; initial?: { key: string; labelId?: string; sensitive: boolean; value: string; description?: string } }) {
  const navigate = useNavigate();
  const labels = useConfigLabels(env);
  const history = useConfigItemHistory(env, id ?? "");
  const [form] = Form.useForm<Values>();
  const [dirty, setDirty] = useState(false);
  const watched = Form.useWatch([], form) as Partial<Values> | undefined;
  const editing = !!id;
  usePageCrumbs(editing ? [{ label: initial?.key ?? "", to: envHref(env, `config/items/${encodeURIComponent(id ?? "")}`) }, { label: T.itemDetail.edit }] : [{ label: T.itemForm.newTitle }]);
  useUnsavedGuard(dirty);

  useEffect(() => {
    form.setFieldsValue({
      labelId: initial?.labelId && initial.labelId !== "default" ? initial.labelId : undefined,
      key: initial?.key ?? "",
      sensitive: initial?.sensitive ?? false,
      value: initial?.sensitive ? "" : initial?.value ?? "",
      description: initial?.description ?? "",
    });
  }, [form, initial]);

  const save = useAction(
    (v: Values) => {
      const body: ConfigItemInput = {
        labelId: v.labelId ?? "",
        key: v.key.trim(),
        sensitive: v.sensitive,
        value: v.sensitive ? "" : (v.value ?? ""),
        secretValue: v.sensitive ? (v.value ?? "") : "",
        description: (v.description ?? "").trim(),
      };
      return id ? configApi.updateItem(env, id, body) : configApi.createItem(env, body);
    },
    {
      success: editing ? T.items.saved : T.items.created,
      invalidate: [configKeys.items(env), ...(id ? [configKeys.history(env, id)] : [])],
      errorToast: false,
      onSuccess: (r) => {
        setDirty(false);
        window.setTimeout(() => navigate(envHref(env, `config/items/${encodeURIComponent(r.id)}`)), 0);
      },
    },
  );

  const sensitive = !!watched?.sensitive;
  const keyText = watched?.key?.trim() ?? "";
  const labelName = (labels.data?.items ?? []).find((l) => l.id === watched?.labelId)?.name ?? T.items.defaultGroup;
  const nextRev = (history.data?.items[0]?.revision ?? 0) + 1;

  return (
    <Card fill>
      <CardHead title={editing ? T.itemForm.editTitle(initial?.key ?? "") : T.itemForm.newTitle} line />
      <CardBody form scroll>
        <FormColumns
          aside={
            <AsideSection title={T.itemForm.summary}>
              <Descriptions
                columns={1}
                items={[
                  { label: T.itemForm.key, value: keyText ? <Mono>{keyText}</Mono> : msg.common.empty },
                  { label: T.itemForm.group, value: labelName },
                  { label: T.items.cols.attrs, value: sensitive ? T.items.encrypted : T.items.plain },
                  editing && { label: T.itemDetail.revisions, value: T.itemDetail.revision(nextRev) },
                ]}
              />
              <Notice type="info">{editing ? T.itemForm.revisionNext : T.itemForm.summaryHint}</Notice>
            </AsideSection>
          }
        >
          <Form form={form} layout="vertical" onFinish={(v) => save.mutate(v)} onValuesChange={() => setDirty(true)}>
            <Form.Item name="labelId" label={T.itemForm.group} extra={T.itemForm.groupHint}>
              <Select allowClear showSearch optionFilterProp="label" loading={labels.isLoading}
                options={(labels.data?.items ?? []).map((l) => ({ value: l.id, label: l.name }))} placeholder={T.items.defaultGroup} />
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
              <Input.TextArea autoSize={{ minRows: 2, maxRows: 5 }} maxLength={1024} />
            </Form.Item>
          </Form>
          {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        </FormColumns>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(-1)} disabled={save.isPending}>{msg.common.cancel}</Button>
        <Button type="primary" loading={save.isPending} onClick={() => form.submit()}>{editing ? T.itemForm.save : T.itemForm.create}</Button>
      </CardFoot>
    </Card>
  );
}
