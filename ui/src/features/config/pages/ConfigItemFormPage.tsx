// 配置项表单（DESIGN.md 5.7、7.10、8.6）。每个环境、主体和对象有独立的草稿与提交生命周期。
import { useState, type KeyboardEvent } from "react";
import { useNavigate, useParams } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { Button, Form, Input, Select, Spin, Switch } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { Mono } from "@/components/Display/Display";
import { ObjectGone } from "@/components/Guard/Guard";
import { Descriptions } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { internalError } from "@/components/Notice/RequestError";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { AsideSection, FormColumns } from "@/components/Overlay/Forms";
import { PageState } from "@/components/States/States";
import { useMe, useNavigation } from "@/lib/auth";
import { envApi, envHref, useRequiredEnvId } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { api, enc } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { configKeys, type ConfigLabel, type ConfigItemRevision } from "../api";
import { readItem, keyError, trim, type Draft } from "../itemForm";
import M from "../itemFormMessages.json";
import { itemScope, useItemSave } from "../useItemSave";

const T = msg.config;
const F = T.itemForm;
type Context = { scope: string; env: string; id?: string; canRead: boolean };

export function ConfigItemFormPage() {
  const { id } = useParams();
  const env = useRequiredEnvId();
  const me = useMe();
  const nav = useNavigation(env);
  const scope = itemScope(env, id, me.data, nav.data);
  if (me.isLoading || nav.isLoading) return <Spin aria-label={msg.common.loading} />;
  if (!scope || nav.error || me.error) return <PageState kind="forbidden" />;
  const context = { scope, env, id, canRead: nav.data?.permissions.includes("config.item:read") === true };
  return <ConfirmProvider key={scope}>{id ? <EditItem {...context} id={id} /> : <ItemForm {...context} />}</ConfirmProvider>;
}

function EditItem(props: Context & { id: string }) {
  const { env, id, scope } = props;
  // 列表查询使用 keepPreviousData，不能将过渡期间的旧列表当作当前对象的编辑初值。
  const query = useQuery({
    queryKey: [...configKeys.item(env, id), "edit", scope],
    queryFn: ({ signal }) => readItem(env, id, signal),
    gcTime: 0,
    refetchOnMount: "always",
  });
  if (query.isLoading || !query.isFetchedAfterMount) return <Spin aria-label={msg.common.loading} />;
  if (isApiError(query.error) && [401, 403].includes(query.error.status)) return <PageState kind="forbidden" />;
  if (query.error && !query.data) {
    const problem = internalError(query.error);
    return (
      <PageState
        kind="error"
        description={problem?.content ?? problem?.text ?? msg.common.errors.readFailed}
        actions={<Button onClick={() => void query.refetch()}>{msg.common.retry}</Button>}
      />
    );
  }
  if (!query.data)
    return <ObjectGone what={T.itemDetail.gone} listLabel={T.itemDetail.backList} listTo={envHref(env, "config/items")} />;
  const initial = query.data.draft;
  if (!initial) return <PageState kind="error" description={M.original} />;
  return <ItemForm {...props} initial={initial} version={query.data.updatedAt} />;
}

function ItemForm({ env, id, scope, initial, canRead, version }: Context & { initial?: Draft; version?: string }) {
  const navigate = useNavigate();
  const [original] = useState(initial);
  const labels = useQuery({
    queryKey: [...configKeys.labels(env), "form", scope],
    queryFn: ({ signal }) => api.get<{ items: ConfigLabel[] }>(envApi(env, "/config-center/labels"), { signal }),
    enabled: canRead,
    gcTime: 0,
  });
  // 历史只取摘要所需的修订号。切换主体或环境即中止旧读取。
  const history = useQuery({
    queryKey: [...configKeys.history(env, id ?? ""), "form", scope],
    queryFn: async ({ signal }) => {
      const { items } = await api.get<{ items: ConfigItemRevision[] }>(
        envApi(env, "/config-center/items/" + enc(id ?? "") + "/history"),
        { signal },
      );
      return (items[0]?.revision ?? 0) + 1;
    },
    enabled: !!id,
    gcTime: 0,
  });
  const [form] = Form.useForm<Draft>();
  const save = useItemSave({ form, scope, id, env, original, initial, version, canRead });
  usePageCrumbs(
    id
      ? [
          { label: original?.key ?? "", to: envHref(env, "config/items/" + encodeURIComponent(id)) },
          { label: T.itemDetail.edit },
        ]
      : [{ label: F.newTitle }],
  );

  const sensitive = Form.useWatch("sensitive", form) ?? original?.sensitive ?? false;
  const key = Form.useWatch("key", form) ?? original?.key ?? "";
  const selected = Form.useWatch("labelId", form);
  const selectedLabel = selected ?? (form.isFieldTouched("labelId") ? undefined : original?.labelId);
  const options = (Array.isArray(labels.data?.items) ? labels.data.items : [])
    .filter((l) => typeof l?.id === "string" && !!l.id && l.id !== "default" && !!trim(l.name))
    .map((l) => ({ value: l.id, label: l.name }));
  if (selectedLabel && !options.some((l) => l.value === selectedLabel))
    options.push({ value: selectedLabel, label: M.unknownLabel });
  const labelName = (value?: string) =>
    !value ? T.items.defaultGroup : (options.find((o) => o.value === value)?.label ?? M.unknownLabel);
  const nextRev = history.data;
  const keep = sensitive && original?.sensitive;
  const valueHint = keep
    ? F.valueKeep
    : sensitive
      ? original
        ? M.toSecret
        : M.newSecret
      : original?.sensitive
        ? M.toPlain
        : undefined;
  const enter = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.nativeEvent.isComposing) return;
    e.preventDefault();
    if (!e.repeat && !save.busy && !save.locked) form.submit();
  };
  const latest = save.latest;
  const disabled = save.busy || save.locked;
  return (
    <Card fill>
      <CardHead title={id ? T.itemDetail.edit : F.newTitle} sub={original?.key} line />
      {/* 窄屏与低视口按内容撑开，避免滚动区尺寸归零而使操作行盖住表单。 */}
      <CardBody form scroll style={{ flexBasis: "auto" }}>
        <FormColumns
          aside={
            <>
              <AsideSection title={F.summary}>
                <Descriptions
                  columns={1}
                  items={[
                    { label: F.key, value: trim(key) ? <Mono>{trim(key)}</Mono> : msg.common.empty },
                    { label: F.group, value: labelName(selectedLabel) },
                    { label: T.items.cols.attrs, value: sensitive ? T.items.encrypted : T.items.plain },
                    !!id && {
                      label: T.itemDetail.revisions,
                      value: nextRev ? T.itemDetail.revision(nextRev) : msg.common.empty,
                    },
                  ]}
                />
                <Notice type="info">{id ? F.revisionNext : F.summaryHint}</Notice>
              </AsideSection>
              {latest && (
                <AsideSection title={M.latest}>
                  <Descriptions
                    columns={1}
                    items={[
                      { label: F.key, value: <Mono>{latest.key}</Mono> },
                      { label: F.group, value: labelName(latest.labelId) },
                      { label: T.items.cols.attrs, value: latest.sensitive ? T.items.encrypted : T.items.plain },
                      { label: F.value, value: latest.sensitive ? T.items.secretMask : latest.value },
                      { label: F.description, value: latest.description },
                    ]}
                  />
                </AsideSection>
              )}
            </>
          }
        >
          {labels.error && (
            <Notice
              type="warning"
              action={
                <Button size="small" onClick={() => void labels.refetch()}>
                  {msg.common.retry}
                </Button>
              }
            >
              {M.labelsFailed}
            </Notice>
          )}
          <Form
            form={form}
            layout="vertical"
            style={{ maxWidth: "calc(var(--hi-space-48) * 13 + var(--hi-space-16))" }}
            initialValues={original ?? { key: "", value: "", description: "", sensitive: false, secretValue: "" }}
            disabled={disabled}
            onFinish={save.submit}
            onValuesChange={save.change}
            scrollToFirstError={{ focus: true, block: "center" }}
            validateTrigger="onBlur"
          >
            <Form.Item
              name="labelId"
              label={F.group}
              extra={save.hasError("labelId") ? undefined : canRead ? F.groupHint : M.noLabels}
            >
              <Select
                allowClear
                showSearch
                optionFilterProp="label"
                loading={labels.isLoading}
                options={options}
                disabled={disabled || !canRead}
                placeholder={T.items.defaultGroup}
              />
            </Form.Item>
            <Form.Item
              name="key"
              label={F.key}
              required
              rules={[
                {
                  validator: (_, v) => {
                    const error = keyError(v);
                    return error ? Promise.reject(new Error(error)) : Promise.resolve();
                  },
                },
              ]}
            >
              <Input placeholder={F.keyPlaceholder} autoFocus={!id} spellCheck={false} onPressEnter={enter} />
            </Form.Item>
            <Form.Item
              name="sensitive"
              label={F.sensitive}
              valuePropName="checked"
              extra={save.hasError("sensitive") ? undefined : keep ? M.secret : F.sensitiveHint}
            >
              <Switch />
            </Form.Item>
            {sensitive ? (
              <Form.Item
                key="secretValue"
                name="secretValue"
                label={F.value}
                preserve={false}
                extra={save.hasError("secretValue") ? undefined : valueHint}
              >
                <Input type="password" autoComplete="new-password" spellCheck={false} onPressEnter={enter} />
              </Form.Item>
            ) : (
              <Form.Item key="value" name="value" label={F.value} extra={save.hasError("value") ? undefined : valueHint}>
                <Input spellCheck={false} onPressEnter={enter} />
              </Form.Item>
            )}
            <Form.Item name="description" label={F.description}>
              <Input.TextArea autoSize={{ minRows: 2, maxRows: 5 }} />
            </Form.Item>
          </Form>
        </FormColumns>
      </CardBody>
      {save.notice && (
        <div tabIndex={-1} ref={save.alert}>
          <Notice type="error">{save.notice}</Notice>
        </div>
      )}
      <CardFoot>
        <Button
          onClick={() => (save.locked ? navigate(envHref(env, canRead ? "config/items" : "home")) : navigate(-1))}
          disabled={save.busy}
        >
          {save.locked ? M.back : msg.common.cancel}
        </Button>
        {save.inspect && (
          <Button type="primary" loading={save.busy} onClick={save.inspect}>
            {M.inspect}
          </Button>
        )}
        {!save.locked && (
          <Button type="primary" loading={save.busy} onClick={() => form.submit()}>
            {save.action}
          </Button>
        )}
      </CardFoot>
    </Card>
  );
}
