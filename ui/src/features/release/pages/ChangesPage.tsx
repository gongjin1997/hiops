// 变更管理（DESIGN.md 7.12，P1）：分批发布变更列表与新建多批次发布变更抽屉。
import { useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { App as AntdApp, Button, Form, Input, Select } from "antd";
import { Plus, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { Grid, HStack, Label, VStack } from "@/components/Layout/Layout";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  createChange,
  releaseKeys,
  useArtifactOptions,
  useChanges,
  useConfigOptions,
  useConfigVersionOptions,
  useNodeOptions,
  type ChangePlan,
} from "../api";
import { changeStateTone, isValidSlug } from "../util";
import s from "../release.module.css";

const C = msg.release.changes;
const ST = msg.release.changeState;

interface ChangeFormValues {
  name: string;
  application: string;
  environment: string;
  artifactId: string;
  configId: string;
  configVersionId: string;
  rationale: string;
  acceptance: string;
}

export function ChangesPage() {
  const env = useRequiredEnvId();
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const { message } = AntdApp.useApp();
  const canCreate = perms.has("release.change:create");
  const list = useListState({ filterKeys: ["state"] });

  const [open, setOpen] = useState(false);
  const [batches, setBatches] = useState<string[][]>([[]]);
  const [form] = Form.useForm<ChangeFormValues>();
  const pickedConfigId = Form.useWatch("configId", form);

  const query = useChanges(env);
  const nodes = useNodeOptions(env);
  const artifacts = useArtifactOptions(env);
  const configs = useConfigOptions(env);
  const configVersions = useConfigVersionOptions(env, pickedConfigId);

  const create = useAction(
    (v: ChangeFormValues) =>
      createChange(env, {
        name: v.name.trim(),
        application: v.application.trim(),
        environment: v.environment.trim(),
        artifactId: v.artifactId,
        configVersionId: v.configVersionId,
        rationale: v.rationale.trim(),
        acceptance: v.acceptance.trim(),
        batches: batches.filter((b) => b.length > 0),
      }),
    {
      invalidate: [releaseKeys.changes(env)],
      success: C.created,
      onSuccess: (res) => {
        setOpen(false);
        form.resetFields();
        setBatches([[]]);
        navigate(envHref(env, `release/changes/${enc(res.id)}`));
      },
    },
  );

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (query.data ?? []).filter((r) => {
      if (list.filters.state && r.state !== list.filters.state) return false;
      if (!kw) return true;
      return (r.spec?.name ?? "").toLowerCase().includes(kw) || (r.spec?.application ?? "").toLowerCase().includes(kw);
    });
  }, [query.data, list.q, list.filters.state]);

  const submit = async () => {
    const v = await form.validateFields();
    const validBatches = batches.filter((b) => b.length > 0);
    if (validBatches.length === 0) {
      void message.error(C.needBatch);
      return;
    }
    await create.mutateAsync(v);
  };

  const cols: Column<ChangePlan>[] = [
    {
      key: "name",
      title: C.cols.name,
      render: (_, r) => <NameLink to={envHref(env, `release/changes/${enc(r.id)}`)}>{r.spec?.name || r.id}</NameLink>,
    },
    { key: "app", title: C.cols.app, width: 140, render: (_, r) => (r.spec?.application ? <Mono>{r.spec.application}</Mono> : msg.common.empty) },
    { key: "env", title: C.cols.targetEnv, width: 112, render: (_, r) => (r.spec?.environment ? <Tag>{r.spec.environment}</Tag> : msg.common.empty) },
    {
      key: "bat",
      title: C.cols.batches,
      width: 108,
      align: "right",
      render: (_, r) => `${r.nextBatch} / ${(r.spec?.batches ?? []).length}`,
    },
    {
      key: "st",
      title: C.cols.state,
      width: 112,
      render: (_, r) => <StatusDot tone={changeStateTone(r.state)}>{ST[r.state] ?? r.state}</StatusDot>,
    },
    { key: "req", title: C.cols.requester, width: 120, render: (_, r) => <Person name={r.requesterName || r.requester} /> },
    { key: "at", title: C.cols.createdAt, width: 176, render: (_, r) => <Time value={r.createdAt} /> },
    {
      key: "ops",
      title: C.cols.actions,
      width: 100,
      render: (_, r) => <RowActions actions={[{ key: "v", label: C.detail, onClick: () => navigate(envHref(env, `release/changes/${enc(r.id)}`)) }]} />,
    },
  ];

  const nodeOpts = (nodes.data ?? []).map((n) => ({ value: n.id, label: `${n.name} (${n.address} · ${n.environment})` }));

  return (
    <Card fill>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: C.search }}
        filters={[
          {
            key: "state",
            label: C.cols.state,
            value: list.filters.state,
            onChange: (v) => list.setFilter("state", v),
            options: Object.entries(ST).map(([value, label]) => ({ value, label })),
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={
          canCreate ? (
            <Button
              type="primary"
              icon={<Plus size={15} />}
              onClick={() => {
                form.resetFields();
                form.setFieldsValue({ environment: "production" });
                setBatches([[]]);
                setOpen(true);
              }}
            >
              {C.create}
            </Button>
          ) : undefined
        }
      />
      <DataTable<ChangePlan>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: C.noMatch } : { title: C.empty, description: C.emptyDesc }}
      />

      <FormDrawer
        open={open}
        title={C.createTitle}
        size={720}
        submitting={create.isPending}
        onClose={() => setOpen(false)}
        onSubmit={() => void submit()}
      >
        <Form form={form} layout="vertical">
          <Form.Item name="name" label={C.name} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Grid cols={2}>
            <Form.Item
              name="application"
              label={C.app}
              rules={[
                { required: true },
                { validator: (_, v: string) => (!v || isValidSlug(v) ? Promise.resolve() : Promise.reject(new Error(msg.release.releases.invalidSlug))) },
              ]}
            >
              <Input />
            </Form.Item>
            <Form.Item name="environment" label={C.targetEnv} rules={[{ required: true }]}>
              <Input />
            </Form.Item>
          </Grid>
          <Form.Item name="artifactId" label={C.artifact} rules={[{ required: true }]}>
            <Select showSearch optionFilterProp="label" options={(artifacts.data ?? []).map((a) => ({ value: a.id, label: `${a.name} · ${a.version}` }))} />
          </Form.Item>
          <Grid cols={2}>
            <Form.Item name="configId" label={C.config} rules={[{ required: true }]}>
              <Select
                showSearch
                optionFilterProp="label"
                onChange={() => form.setFieldValue("configVersionId", undefined)}
                options={(configs.data ?? []).map((c) => ({ value: c.id, label: c.name }))}
              />
            </Form.Item>
            <Form.Item name="configVersionId" label={C.configVersion} rules={[{ required: true }]}>
              <Select disabled={!pickedConfigId} options={(configVersions.data ?? []).map((cv) => ({ value: cv.id, label: `v${cv.version}` }))} />
            </Form.Item>
          </Grid>
          <Form.Item name="rationale" label={C.rationale} rules={[{ required: true }]}>
            <Input.TextArea rows={2} />
          </Form.Item>
          <Form.Item name="acceptance" label={C.acceptance} rules={[{ required: true }]}>
            <Input.TextArea rows={2} />
          </Form.Item>
          <VStack gap={8}>
            <HStack justify="between">
              <Label>{C.batches}</Label>
              <Button size="small" icon={<Plus size={14} />} onClick={() => setBatches((prev) => [...prev, []])}>
                {C.addBatch}
              </Button>
            </HStack>
            {batches.map((b, idx) => (
              <div key={idx} className={s.box}>
                <HStack justify="between">
                  <span className={s.strong}>{C.batchLabel(idx)}</span>
                  {batches.length > 1 && (
                    <Button size="small" type="text" danger icon={<Trash2 size={14} />} onClick={() => setBatches((prev) => prev.filter((_, i) => i !== idx))} />
                  )}
                </HStack>
                <Select
                  mode="multiple"
                  showSearch
                  optionFilterProp="label"
                  value={b}
                  onChange={(vals) => setBatches((prev) => prev.map((x, i) => (i === idx ? vals : x)))}
                  options={nodeOpts}
                />
              </div>
            ))}
          </VStack>
        </Form>
      </FormDrawer>
    </Card>
  );
}
