import { useQuery } from "@tanstack/react-query";
import { Button, Checkbox, Input, InputNumber, Select, Flex, Row, Col } from "antd";
import { msg } from "@/i18n";
import type { FlowTemplateRow, ReleaseInput, ScheduleRecord } from "../api";
import type { Session } from "../flowProjects/lookup";
import { inputs, message, sources, validRelease } from "./catalog";
import { effective, fields, formats, receipt, type Binding } from "./model";
import { ownerLabel } from "../catalog/ownership";
import L from "./messages.json";
import { Field, Hint, Notice } from "@/foundation";

const labels = [L.binary, "Elasticsearch", L.generic];
const search = { optionFilterProp: "label" } as const;
const fresh = { staleTime: 0, gcTime: 0, retry: false, refetchOnWindowFocus: false };
const R = msg.release.releases;

type Props = { session: Session; value: ReleaseInput; busy: boolean; change: (r: ReleaseInput) => void;
  override?: { binding: Binding; set: (patch: Binding) => void } };

export function DeployFields({ session, value, busy, change, override }: Props) {
  const { env, key, deploy } = session;
  const merged = { ...value, ...override?.binding };
  const release = { ...merged, nodeIds: Array.isArray(merged.nodeIds) ? merged.nodeIds : [] };
  const base = useQuery({ ...fresh, queryKey: [env, "release", "fixed", key], enabled: deploy,
    queryFn: ({ signal }) => sources(env, signal) });
  const target = value.environment;
  const app = value.application;
  const known = !base.error && base.data?.targets.some(t => t.id === target) && base.data.apps.some(a => a.id === app);
  const catalog = useQuery({ ...fresh, queryKey: [env, "release", "fixed", key, target, app], enabled: deploy && !!target && !!known,
    queryFn: ({ signal }) => inputs(env, target, signal, app) });
  if (!deploy) return <Notice type="warning">{L.denied}</Notice>;
  const baseData = !base.error && !base.isFetching ? base.data : undefined;
  const items = known && !catalog.error && !catalog.isFetching ? catalog.data : undefined;
  const err = base.error || (known && catalog.error);
  const update = (patch: Partial<ReleaseInput>) => change({ ...value, ...patch });
  const mutate = (patch: Binding) => override ? override.set({ ...override.binding, ...patch }) : update(patch);
  const options = (rows: { id: string; name: string }[] = []) =>
    rows.map(r => ({ value: r.id, label: r.name === r.id ? r.id : r.name + " · " + r.id }));
  const toggle = (field: typeof fields[number]) => {
    if (!override) return;
    const next = { ...override.binding };
    if (Object.hasOwn(next, field)) delete next[field];
    else if (field === "nodeIds") next.nodeIds = [...release.nodeIds];
    else next[field] = value[field];
    override.set(next);
  };
  const inherited = (field: typeof fields[number]) => !!override && !Object.hasOwn(override.binding, field);
  const label = (field: typeof fields[number]) => override ? <Flex gap={8} wrap align="center">
    <span>{L[field]}</span>
    <Checkbox aria-label={L.override + L[field]} disabled={busy} checked={!inherited(field)}
      onChange={() => toggle(field)}>{inherited(field) ? L.inherit : L.override}</Checkbox>
  </Flex> : L[field];
  const blocked = busy || !baseData;
  const selected = items?.history.find(r => r.versionId === release.configVersionId);
  return <Flex vertical gap={8}>
    {err && <Notice type="error">{message(err)}</Notice>}
    <Flex gap={8} wrap align="center" justify="space-between">
      <Hint>{override ? value.application + " · " + value.environment + " · " + value.name : L.chooseTarget}</Hint>
      <Button size="small" disabled={busy || base.isFetching || catalog.isFetching}
        onClick={() => { void base.refetch(); if (known) void catalog.refetch(); }}>{msg.common.refresh}</Button>
    </Flex>
    {!override && <>
      <Field required label={L.name}>
        <Input aria-label={L.name} maxLength={160} value={value.name} disabled={busy} onChange={e => update({ name: e.target.value })} />
      </Field>
      <Row gutter={[24, 16]}>
        <Col xs={24} lg={12}><Field required label={L.app}>
          <Select aria-label={L.app} disabled={blocked} value={value.application || undefined} showSearch={search}
            onChange={application => {
              const previous = items?.history.find(r => r.versionId === value.configVersionId);
              update({ application, configVersionId: previous && !previous.application ? previous.versionId : "" });
            }} options={options(baseData?.apps)} />
        </Field></Col>
        <Col xs={24} lg={12}><Field required label={L.target}>
          <Select aria-label={L.target} disabled={blocked} value={target || undefined} showSearch={search}
            options={options(baseData?.targets)} onChange={environment => update({ environment, nodeIds: [], configVersionId: "" })} />
        </Field></Col>
      </Row>
    </>}
    <Row gutter={[24, 16]}>
      <Col xs={24} lg={12}><Field label={label("artifactId")} required={!override}>
        <Select aria-label={L.artifactId} disabled={blocked || inherited("artifactId")} showSearch={search}
          options={(baseData?.artifacts ?? []).map(a => ({ value: a.id, label: [a.name, a.version, a.id].join(" · ") }))}
          value={release.artifactId || undefined} onChange={artifactId => mutate({ artifactId })} />
      </Field></Col>
      <Col xs={24} lg={12}><Field label={label("configVersionId")} required={!override}>
        <Select aria-label={L.configVersionId} disabled={blocked || !items || inherited("configVersionId")} showSearch={search}
          loading={catalog.isFetching} options={(items?.history ?? []).map(c => ({
            value: c.versionId, label: [c.name, "v" + c.version, c.versionId, ownerLabel(c)].join(" · "),
          }))} value={selected?.versionId} onChange={configVersionId => mutate({ configVersionId })} />
      </Field></Col>
    </Row>
    <Field label={label("nodeIds")} required={!override}>
      <Select aria-label={L.nodeIds} disabled={blocked || !items || inherited("nodeIds")} showSearch={search}
        mode="multiple" maxTagCount={5} maxCount={100} options={options(items?.nodes)} loading={catalog.isFetching}
        value={release.nodeIds} onChange={nodeIds => mutate({ nodeIds })} />
      <Hint>{L.nodes}</Hint>
    </Field>
    {items && (!items.history.length || !items.nodes.length) ? <Notice type="warning">{L.empty}</Notice> :
      baseData && target && app && (!known || (items && release.artifactId && release.configVersionId && release.nodeIds.length > 0 &&
        !validRelease(release, baseData, items))) ? <Notice type="warning">{L.invalid}</Notice> : null}
    {!override && <Row gutter={[24, 16]}>
      <Col xs={24} lg={8}><Field label={L.format}>
        <Select aria-label={L.format} allowClear placeholder={L.auto} value={value.packageFormat || undefined} disabled={busy}
          options={formats.map((v, i) => ({ value: v, label: labels[i] }))} onChange={packageFormat => update({ packageFormat })} />
      </Field></Col>
      <Col xs={24} lg={8}><Field label={R.maxDownloads}><InputNumber controls={false} aria-label={L.downloads} min={0} precision={0} disabled={busy} style={{ width: "100%" }}
        value={value.maxConcurrentDownloads} onChange={n => update({ maxConcurrentDownloads: n ?? undefined })} /></Field></Col>
      <Col xs={24} lg={8}><Field label={R.maxInstalls}><InputNumber controls={false} aria-label={L.installs} min={0} precision={0} disabled={busy} style={{ width: "100%" }}
        value={value.maxConcurrentInstalls} onChange={n => update({ maxConcurrentInstalls: n ?? undefined })} /></Field></Col>
    </Row>}
  </Flex>;
}

export function EffectiveBindings({ template, row, detail }: {
  template?: FlowTemplateRow; row: ScheduleRecord; detail?: ScheduleRecord;
}) {
  if (!detail || !template || !receipt(row.projectId, row, detail, row.id) ||
    template.id !== detail.templateId || template.revision !== detail.revision) return <Notice type="warning">{L.unreadable}</Notice>;
  let values;
  try { values = effective(template, detail.bindings); }
  catch { return <Notice type="warning">{L.unreadable}</Notice>; }
  return values.length ? <Flex vertical gap={8}>
      <strong>{L.effective}</strong>
      {values.map(({ key, release }) => <div key={key}>
        <strong>{key} · {release.application} · {release.environment}</strong>
        {fields.map(field => <div key={field}>{L[field]} · {Object.hasOwn(detail.bindings[key] ?? {}, field) ? L.override : L.inherit}
          {" · "}{field === "nodeIds" ? release.nodeIds.join(msg.common.listSep) : release[field]}</div>)}
      </div>)}
    </Flex> : null;
}
