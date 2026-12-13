// 配置项详情（DESIGN.md 7.10，P3）：左栏对象面板，右栏当前内容与修订历史，可与当前内容对比。
// 加密内容默认只显示“已设置”；有 config.item:reveal 的人可以“显示明文”，服务端记审计，明文不缓存、离开即清除。
import { useMemo, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { Button } from "antd";
import { Eye, EyeOff, Pencil, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { CodeViewer, DiffViewer } from "@/components/Code/Code";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { ObjectGone } from "@/components/Guard/Guard";
import { ObjectPanel } from "@/components/Info/Info";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormModal } from "@/components/Overlay/Forms";
import { PageState } from "@/components/States/States";
import { Tag } from "@/components/Status/Status";
import { envHref } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { useAction, errorText } from "@/lib/query/action";
import { configApi, configKeys, useConfigItemHistory, useConfigItems, useConfigLabels, type ConfigItemRevision } from "../api";
import { compact, useDeleteConfirm, useEnvAccess } from "../util";
import s from "../config.module.css";

const T = msg.config;
const D = T.itemDetail;

export function ConfigItemDetailPage() {
  const { id = "" } = useParams();
  const { env, can } = useEnvAccess();
  const navigate = useNavigate();
  const items = useConfigItems(env);
  const labels = useConfigLabels(env);
  const history = useConfigItemHistory(env, id);
  const item = useMemo(() => items.data?.items.find((it) => it.id === id), [items.data, id]);
  const [plain, setPlain] = useState<string | null>(null);
  const [compare, setCompare] = useState<ConfigItemRevision | null>(null);
  const confirmDelete = useDeleteConfirm();
  usePageCrumbs([item && { label: item.key }]);

  const reveal = useAction(() => configApi.revealItem(env, id), { onSuccess: (r) => setPlain(r.value) });
  const remove = useAction(() => configApi.deleteItem(env, id), {
    success: T.items.deleted,
    invalidate: [configKeys.items(env)],
    errorToast: false,
    onSuccess: () => navigate(envHref(env, "config/items"), { replace: true }),
  });

  if (items.isLoading) return null;
  if (items.error) return <PageState kind="error" description={errorText(items.error)} />;
  if (!item) return <ObjectGone what={D.gone} listLabel={D.backList} listTo={envHref(env, "config/items")} />;

  const canWrite = can("config.item:write");
  const canReveal = can("config.item:reveal");
  const label = item.labelId && item.labelId !== "default" ? (labels.data?.items ?? []).find((l) => l.id === item.labelId)?.name ?? item.labelId : T.items.defaultGroup;
  const shown = item.sensitive ? plain : item.value;

  const revColumns = compact<Column<ConfigItemRevision>>([
    { key: "rev", title: T.itemDetail.revisions, width: 96, render: (_, r) => <span className={s.revName}>{D.revision(r.revision)}</span> },
    {
      key: "value", title: T.items.cols.value,
      render: (_, r) => (r.body.sensitive ? <span className={s.muted}>{D.secretInRevision}</span> : <span className={s.preview}><Mono>{r.body.value || msg.common.empty}</Mono></span>),
    },
    { key: "actor", title: T.items.cols.updatedBy, render: (_, r) => <Person name={r.actor} /> },
    { key: "at", title: T.items.cols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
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
    <SplitCard>
      <Pane width="side">
        <ObjectPanel
          name={<Mono>{item.key}</Mono>}
          meta={item.sensitive ? <Tag>{T.items.encrypted}</Tag> : <Tag outline>{T.items.plain}</Tag>}
          facts={[
            { label: D.facts.group, value: label },
            { label: D.facts.app, value: item.appId ? <Mono>{item.appId}</Mono> : msg.common.empty },
            { label: D.facts.updatedBy, value: item.updatedBy || msg.common.empty },
            { label: D.facts.updatedAt, value: <Time value={item.updatedAt} /> },
          ]}
        />
        {canWrite && (
          <div className={s.side}>
            <HStack gap={8}>
              <Button icon={<Pencil size={16} aria-hidden />} onClick={() => navigate(envHref(env, `config/items/${encodeURIComponent(item.id)}/edit`))}>{D.edit}</Button>
              <Button danger icon={<Trash2 size={16} aria-hidden />}
                onClick={() => void confirmDelete({ title: T.items.deleteTitle(item.key), content: T.items.deleteBody, name: item.key, okText: D.delete, onOk: () => remove.mutateAsync() })}>
                {D.delete}
              </Button>
            </HStack>
          </div>
        )}
      </Pane>
      <Pane>
        <VStack gap={24} pad="content" scroll fill>
          <VStack gap={12}>
            <SectionTitle
              extra={item.sensitive && item.hasValue && canReveal && (
                plain === null
                  ? <Button size="small" icon={<Eye size={14} aria-hidden />} loading={reveal.isPending} onClick={() => reveal.mutate()} title={D.revealHint}>{D.reveal}</Button>
                  : <Button size="small" icon={<EyeOff size={14} aria-hidden />} onClick={() => setPlain(null)}>{D.hide}</Button>
              )}
            >
              {D.value}
            </SectionTitle>
            {item.description && <div className={s.muted}>{item.description}</div>}
            {item.sensitive && shown === null
              ? <Notice type="info">{item.hasValue ? T.items.hasValue : T.items.noValue}</Notice>
              : <CodeViewer value={shown ?? ""} language="text" ariaLabel={D.value} minHeight={120} />}
          </VStack>
          <VStack gap={12}>
            <SectionTitle>{D.revisions}</SectionTitle>
            <DataTable<ConfigItemRevision>
              inset
              noFoot
              columns={revColumns}
              rowKey={(r) => String(r.revision)}
              data={history.data?.items}
              query={history}
              empty={{ title: D.noRevisions }}
              ariaLabel={D.revisions}
            />
          </VStack>
        </VStack>
      </Pane>
      <FormModal open={!!compare} title={compare ? D.comparing(compare.revision) : ""} onClose={() => setCompare(null)} onSubmit={() => setCompare(null)} readOnly width={800}>
        {compare && <DiffViewer before={compare.body.value ?? ""} after={item.value} language="text" />}
      </FormModal>
    </SplitCard>
  );
}
