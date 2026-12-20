// 配置项详情（docs/design/页面设计.md 7.10，P3）：左栏对象面板，右栏当前内容与修订历史，可与当前内容对比。
// 敏感值只写不读，详情与修订都只展示设置状态。
import { useMemo, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { Button, Tag, Flex } from "antd";
import { Pencil, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { CodeViewer, DiffViewer } from "@/components/Code/Code";
import { envHref, useCurrentEnvironment } from "@/lib/env";
import { formatActorName } from "@/lib/format";
import { usePageCrumbs } from "@/lib/page/meta";
import { useAction, errorText } from "@/lib/query/action";
import { isApiError } from "@/lib/request/errors";
import { configApi, configKeys, useConfigItemHistory, useConfigItems, useConfigLabels, type ConfigItemRevision } from "../api";
import M from "../itemFormMessages.json";
import { compact, useDeleteConfirm, useEnvAccess } from "../util";
import s from "../config.module.css";
import { type Column, ConfirmProvider, DataTable, FormModal, Mono, Notice, ObjectGone, ObjectSummary, PageLoading, PageState, PaneSection, Person, RowActions, SectionTitle, SplitPanel, Time, TIME_WIDTH } from "@/foundation";

const T = msg.config;
const D = T.itemDetail;
const RAW_HEX_32 = /^[0-9a-f]{32}$/i;

export function ConfigItemDetailPage() {
  const { id = "" } = useParams();
  const { env, can } = useEnvAccess();
  const canWrite = can("config.item:write");
  return (
    <ConfirmProvider key={`${env}:${id}:${canWrite}`}>
      <ConfigItemDetailContent id={id} env={env} canWrite={canWrite} />
    </ConfirmProvider>
  );
}

function ConfigItemDetailContent({ id, env, canWrite }: { id: string; env: string; canWrite: boolean }) {
  const navigate = useNavigate();
  const { env: currentEnv } = useCurrentEnvironment();
  const items = useConfigItems(env);
  const labels = useConfigLabels(env);
  const history = useConfigItemHistory(env, id);
  const item = useMemo(() => (items.isError ? undefined : items.data?.items.find((it) => it.id === id)), [items.data, items.isError, id]);
  const [compare, setCompare] = useState<ConfigItemRevision | null>(null);
  const confirmDelete = useDeleteConfirm();
  usePageCrumbs([item && { label: item.key }]);
  const remove = useAction(() => configApi.deleteItem(env, id), {
    success: T.items.deleted,
    invalidate: [configKeys.items(env)],
    errorToast: false,
    onSuccess: () => navigate(envHref(env, "config/items"), { replace: true }),
  });

  if (items.isLoading) return <PageLoading />;
  if (items.error) {
    if (isApiError(items.error) && [401, 403].includes(items.error.status)) return <PageState kind="forbidden" />;
    return <PageState kind="error" description={errorText(items.error)} actions={<Button onClick={() => void items.refetch()}>{msg.common.retry}</Button>} />;
  }
  if (!item) return <ObjectGone what={D.gone} listLabel={D.backList} listTo={envHref(env, "config/items")} />;

  const label = item.labelId && item.labelId !== "default"
    ? (labels.data?.items ?? []).find((l) => l.id === item.labelId)?.name ?? M.unknownLabel
    : T.items.defaultGroup;
  const appDisplay = !item.appId
    ? msg.common.empty
    : item.appId === currentEnv?.appId || item.appId === env || RAW_HEX_32.test(item.appId)
      ? (currentEnv?.name || msg.common.empty)
      : <Mono>{item.appId}</Mono>;


  const revColumns = compact<Column<ConfigItemRevision>>([
    { key: "rev", title: T.itemDetail.revisions, width: 96, render: (_, r) => <span className={s.revName}>{D.revision(r.revision)}</span> },
    {
      key: "value", title: T.items.cols.value,
      render: (_, r) => (item.sensitive || r.body.sensitive ? <span className={s.muted}>{D.secretInRevision}</span> : <span className={s.preview}><Mono>{r.body.value || msg.common.empty}</Mono></span>),
    },
    { key: "actor", title: T.items.cols.updatedBy, render: (_, r) => <Person name={formatActorName(r.actor)} /> },
    { key: "at", title: T.items.cols.updatedAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.createdAt} /> },
    {
      key: "ops", title: T.items.cols.actions, width: 112,
      render: (_, r) => (
        <RowActions
          actions={[{
            key: "compare", label: D.compare, onClick: () => setCompare(r),
            disabled: !!r.body.sensitive || item.sensitive, disabledReason: D.secretInRevision,
          }]}
        />
      ),
    },
  ]);

  return (
    <>
      <SplitPanel
        side={<>
          <ObjectSummary
            name={<Mono>{item.key}</Mono>}
            meta={item.sensitive ? <Tag>{T.items.encrypted}</Tag> : <Tag variant="outlined">{T.items.plain}</Tag>}
            facts={[
              { label: D.facts.group, value: label },
              { label: D.facts.app, value: appDisplay },
              { label: D.facts.updatedBy, value: formatActorName(item.updatedBy) || msg.common.empty },
              { label: D.facts.updatedAt, value: <Time value={item.updatedAt} /> },
            ]}
          />
          {canWrite && (
            <div className={s.side}>
              <Flex wrap align="center" gap={8}>
                <Button icon={<Pencil size={16} aria-hidden />} onClick={() => navigate(envHref(env, `config/items/${encodeURIComponent(item.id)}/edit`))}>{D.edit}</Button>
                <Button danger icon={<Trash2 size={16} aria-hidden />}
                  onClick={() => void confirmDelete({ title: T.items.deleteTitle(item.key), content: T.items.deleteBody, name: item.key, okText: D.delete, onOk: () => remove.mutateAsync() })}>
                  {D.delete}
                </Button>
              </Flex>
            </div>
          )}
        </>}
      >
        <PaneSection>
          <Flex vertical gap={12}>
            <SectionTitle>{D.value}</SectionTitle>
            {item.description && <div className={s.muted}>{item.description}</div>}
            {item.sensitive
              ? <Notice type="info">{item.hasValue ? T.items.hasValue : T.items.noValue}</Notice>
              : <CodeViewer value={item.value ?? ""} language="text" ariaLabel={D.value} minHeight={120} />}
          </Flex>
          <Flex vertical gap={12}>
            <SectionTitle>{D.revisions}</SectionTitle>
            <DataTable<ConfigItemRevision>
              variant="inset"
              noFoot
              columns={revColumns}
              rowKey={(r) => String(r.revision)}
              data={history.data?.items}
              query={history}
              empty={{ title: D.noRevisions }}
              ariaLabel={D.revisions}
            />
          </Flex>
        </PaneSection>
      </SplitPanel>
      <FormModal open={!!compare} title={compare ? D.comparing(compare.revision) : ""} onClose={() => setCompare(null)} onSubmit={() => setCompare(null)} readOnly width={800}>
        {compare && <DiffViewer before={compare.body.value ?? ""} after={item.value} language="text" />}
      </FormModal>
    </>
  );
}
