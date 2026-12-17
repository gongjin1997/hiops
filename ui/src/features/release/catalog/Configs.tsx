import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useSearchParams } from "react-router";
import { App, Button, Checkbox, Form, Input, Select, Spin, Flex, Row, Col } from "antd";
import { msg } from "@/i18n";
import { DiffViewer } from "@/components/Code/Code";
import { EnvironmentCandidate } from "@/components/EnvironmentCandidate/EnvironmentCandidate";
import { useCandidateCheck, type Selection } from "@/components/EnvironmentCandidate/api";
import { useListState } from "@/lib/list";
import { isApiError } from "@/lib/request/errors";
import type { Access } from "./access";
import { base, check, configs, fresh, history, report, type Configuration, type Revision } from "./data";
import { contentOK, saveConfig } from "./configuration";
import { useOperation } from "./operation";
import { ownerLabel } from "./ownership";
import L from "./messages.json";
import { CopyText, DataTable, FormDrawer, Notice, RowActions, useUnsavedGuard, type Column } from "@/foundation";

type Drawer = { file?: Revision; readOnly?: boolean };
type Entry = { name: string; application?: Selection; environment: Selection; content?: string };

function Compare({ rows }: { rows: Configuration[] }) {
  const [left, setLeft] = useState(rows[1] ?? rows[0]);
  const [right, setRight] = useState(rows[0]);
  const options = rows.map(r => ({ value: r.versionId, label: "v" + r.version }));
  const select = (label: string, current: Configuration, change: (value: Configuration) => void) =>
    <Form.Item label={label}>
      <Flex vertical gap={4}>
        <Select aria-label={label} value={current.versionId} options={options}
          onChange={id => change(rows.find(r => r.versionId === id)!)} />
        <CopyText value={current.versionId} head={8} />
      </Flex>
    </Form.Item>;
  return <Flex vertical gap={16}>
    <Flex gap={8} wrap align="center">{L.configOwner} · {ownerLabel(right)} · {right.environment}</Flex>
    <Form layout="vertical">
      <Row gutter={[24, 16]}><Col xs={24} lg={12}>{select(L.left, left, setLeft)}</Col><Col xs={24} lg={12}>{select(L.right, right, setRight)}</Col></Row>
    </Form>
    <DiffViewer before={left.content} after={right.content} />
  </Flex>;
}

function Editor({ s, view: { file, readOnly }, close }: { s: Access; view: Drawer; close: (saved?: Revision) => void }) {
  const [form] = Form.useForm<Entry>();
  // The keyed page remounts on an authority change. Background identity refreshes must not replace the draft.
  const [origin] = useState(s);
  const [rows, setRows] = useState<Configuration[]>([]);
  const [before, setBefore] = useState<Configuration>();
  const [conflict, setConflict] = useState(false);
  const [latest, setLatest] = useState<Configuration>();
  const [bind, setBind] = useState(true);
  const [dirty, setDirty] = useState(false);
  const [failure, setFailure] = useState("");
  const [reload, setReload] = useState(0);
  const content = Form.useWatch("content", form) ?? "";
  const { busy, error, run } = useOperation(s);
  const verify = useCandidateCheck(s.env, !file && s.settings);
  useUnsavedGuard(dirty);
  useEffect(() => {
    if (!file) return;
    const task = new AbortController();
    void history(origin, file, task.signal).then(items => {
      if (task.signal.aborted) return;
      setBefore(items[0]);
      setRows(items);
      if (!readOnly) form.setFieldValue("content", items[0].content);
    }).catch(err => { if (!task.signal.aborted) setFailure(report(err)); });
    return () => task.abort();
  }, [origin, file, form, readOnly, reload]);

  const save = (entry: Entry) => void run(async signal => {
    if (readOnly || conflict || !s.edit || (!!file !== !!before)) return;
    let verified = !!before;
    try {
      if (!before) {
        if (bind && !entry.application) throw new Error(L.invalid);
        await verify(entry.environment, bind ? entry.application : undefined);
        verified = true;
      }
      const saved = await saveConfig(s, before ?? { name: entry.name.trim(), environment: entry.environment.id, application: bind ? entry.application?.id : undefined }, before, entry.content ?? "", signal);
      check(s, signal);
      close(saved);
    } catch (err) {
      if (signal.aborted) return;
      if (!before && bind && isApiError(err) && err.status === 422 && err.fieldErrors.some(e => e.field === "application")) {
        form.setFields([{ name: "application", errors: [L.invalidApplication] }]);
        form.scrollToField("application", { focus: true });
        return;
      }
      if (!verified) throw new Error(L.invalid);
      if (!before || !isApiError(err) || err.status !== 409) throw err;
      setLatest(undefined);
      setConflict(true);
    }
  }, true);
  const loading = !!file && !rows.length;
  return <FormDrawer open title={file ? (readOnly ? L.history : L.edit) + " · " + file.name : L.add}
    dirty={dirty} error={error} submitting={busy} readOnly={readOnly || conflict || loading || error === L.unavailable}
    onClose={() => { if (!busy) close(); }} onSubmit={() => form.submit()}>
    {loading ? failure ? <Notice type="error" action={<Button onClick={() => { setFailure(""); setReload(v => v + 1); }}>{L.retry}</Button>}>{failure}</Notice> : <Spin /> :
      readOnly ? <Compare rows={rows} /> :
      <Form layout="vertical" form={form} disabled={busy} onValuesChange={() => setDirty(true)} onFinish={save}>
        {before ? <Row gutter={[24, 16]}>
          <Col xs={24} lg={12}><Form.Item label={L.configOwner}>{ownerLabel(before)}</Form.Item></Col>
          <Col xs={24} lg={12}><Form.Item label={L.target}><Flex gap={8} wrap align="center">{before.environment} · v{before.version}<CopyText value={before.versionId} /></Flex></Form.Item></Col>
        </Row> : <>
          <Form.Item name="name" label={L.config} rules={[{ required: true, whitespace: true }]}><Input maxLength={128} /></Form.Item>
          <Form.Item extra={L.ownerHint}>
            <Checkbox checked={bind} onChange={e => {
              setBind(e.target.checked);
              form.setFieldValue("application", undefined);
              setDirty(true);
            }}>{L.bind}</Checkbox>
          </Form.Item>
          <Row gutter={[24, 16]}>
            <Col xs={24} lg={12}>{bind && <EnvironmentCandidate env={s.env} field="application" />}</Col>
            <Col xs={24} lg={12}><EnvironmentCandidate env={s.env} field="environment" /></Col>
          </Row>
        </>}
        <Form.Item label={L.body} name="content" rules={[{ validator: (_, v) => contentOK(v ?? "") ? Promise.resolve() : Promise.reject(L.contentLimit) }]}>
          <Input.TextArea rows={10} autoComplete="off" spellCheck={false} />
        </Form.Item>
        {conflict && before && <Flex vertical gap={12}>
          <Notice type="warning" title={L.conflict}>{L.preserve}</Notice>
          {!latest ? <Button loading={busy} onClick={() => void run(async signal => {
            const current = (await history(s, before, signal))[0];
            if (current.version <= before.version) throw new Error(L.invalid);
            setLatest(current);
          })}>{L.readLatest}</Button> :
          <>
            <Flex gap={8} wrap align="center">{L.compareDraft} · v{latest.version}<CopyText value={latest.versionId} /></Flex>
            <DiffViewer before={latest.content} after={content} />
            <Button onClick={() => { setBefore(latest); setConflict(false); }}>{L.adopt}</Button>
          </>}
        </Flex>}
      </Form>}
  </FormDrawer>;
}

export function Configs({ s }: { s: Access }) {
  const [, setParams] = useSearchParams();
  const list = useListState({ filterKeys: ["environment", "application", "unassigned"] });
  const target = list.filters.environment;
  const legacy = list.filters.unassigned === "1";
  const application = legacy ? undefined : list.filters.application;
  const filtered = !!target || !!application;
  const directory = useQuery({ ...fresh, queryKey: [...base(s), "configs"], queryFn: ({ signal }) => configs(s, signal) });
  const selection = useQuery({ ...fresh, queryKey: [...base(s), "configs", target, application],
    enabled: filtered && directory.isSuccess, queryFn: ({ signal }) => configs(s, signal, target, application) });
  const query = filtered && directory.isSuccess ? selection : directory;
  const rows = query.error ? [] : query.data ?? [];
  const available = directory.error ? [] : directory.data ?? [];
  const choices = (key: "environment" | "application") => [...new Set(available.map(r => r[key]))]
    .flatMap(value => value ? [{ value, label: value }] : []);
  const refresh = () => {
    void directory.refetch().then(result => { if (filtered && result.isSuccess && s.current()) void selection.refetch(); });
  };
  const [view, setView] = useState<Drawer>();
  const { message } = App.useApp();
  const columns: Column<Revision>[] = [
    { key: "name", title: L.config, dataIndex: "name", ellipsis: true },
    { key: "owner", title: L.configOwner, width: 160, render: (_, r) => ownerLabel(r) },
    { key: "target", title: L.target, width: 120, dataIndex: "environment" },
    { key: "revision", title: L.revision, width: 88, render: (_, r) => "v" + r.version },
    { key: "id", title: L.configId, width: 168, defaultHidden: true, render: (_, r) => <CopyText value={r.versionId} head={8} /> },
    {
      key: "actions",
      title: L.action,
      width: 144,
      render: (_, file) => (
        <RowActions
          actions={[
            { key: "history", label: L.history, disabled: query.isFetching, disabledReason: msg.common.loading, onClick: () => setView({ file, readOnly: true }) },
            s.edit ? { key: "edit", label: L.edit, disabled: query.isFetching, disabledReason: msg.common.loading, onClick: () => setView({ file }) } : false,
          ]}
        />
      ),
    },
  ];
  return <>
    <DataTable
      id="release.configs"
      variant="bare"
      toolbar={{
        filters: [
          ...(!legacy ? [{ key: "application", label: L.application, value: application, options: choices("application"),
            onChange: (value?: string) => list.setFilter("application", value) }] : []),
          { key: "environment", label: L.target, value: target, options: choices("environment"),
            onChange: value => list.setFilter("environment", value) },
        ],
        moreFilters: <Checkbox checked={legacy} onChange={event => {
          const on = event.target.checked;
          setParams(prev => {
            const next = new URLSearchParams(prev);
            next.delete("application");
            if (on) next.set("unassigned", "1");
            else next.delete("unassigned");
            return next;
          }, { replace: true });
        }}>{L.legacyOnly}</Checkbox>,
        filtered: list.filtered,
        onReset: list.reset,
        onRefresh: refresh,
        refreshing: query.isFetching || directory.isFetching,
        updatedAt: query.dataUpdatedAt,
        actions: s.edit && s.settings && <Button type="primary" disabled={query.isFetching || query.isError} onClick={() => setView({})}>{L.add}</Button>,
      }} columns={columns} data={legacy ? rows.filter(r => !r.application) : rows} rowKey={r => r.id} query={query} empty={{ title: list.filtered ? L.missing : L.emptyConfigs }} />
    {view && <Editor s={s} view={view} close={saved => {
      setView(undefined);
      if (saved) {
        void message.success(L.updated);
        refresh();
      }
    }} />}
  </>;
}
