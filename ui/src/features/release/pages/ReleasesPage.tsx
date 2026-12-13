// 发布记录（DESIGN.md 7.12，P1）：应用发布列表、受控发布发起抽屉（含并发下载/安装限流与生产二次确认）、终止/重试/回滚。
import { useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { Button, Form, Input, InputNumber, Select } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { EnvironmentCandidate } from "@/components/EnvironmentCandidate/EnvironmentCandidate";
import { useCandidateCheck, type Selection } from "@/components/EnvironmentCandidate/api";
import { Grid } from "@/components/Layout/Layout";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { errorText, useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  createRelease,
  releaseAction,
  releaseKeys,
  useArtifactOptions,
  useConfigOptions,
  useConfigVersionOptions,
  useNodeOptions,
  useReleases,
  type ReleaseInput,
  type ReleaseRecord,
} from "../api";
import { releaseStatusTone } from "../util";

const R = msg.release.releases;
const ST = msg.release.status;

interface ReleaseFormValues {
  name: string;
  application: Selection;
  environment: Selection;
  artifactId: string;
  configId: string;
  configVersionId: string;
  nodeIds: string[];
  maxConcurrentDownloads?: number;
  maxConcurrentInstalls?: number;
}

export function ReleasesPage() {
  const env = useRequiredEnvId();
  return <EnvironmentReleases key={env} env={env} />;
}

function EnvironmentReleases({ env }: { env: string }) {
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const list = useListState({ filterKeys: ["status"] });

  const canExec = perms.has("release.release:execute");
  const canRollback = perms.has("release.release:rollback") || canExec;

  const [createOpen, setCreateOpen] = useState(false);
  const [form] = Form.useForm<ReleaseFormValues>();
  const pickedConfigId = Form.useWatch("configId", form);

  const query = useReleases(env);
  const nodes = useNodeOptions(env);
  const artifacts = useArtifactOptions(env);
  const configs = useConfigOptions(env);
  const configVersions = useConfigVersionOptions(env, pickedConfigId);

  const checkCandidates = useCandidateCheck(env, createOpen && canExec && perms.has("env.settings:read"));
  const submitRelease = useAction(async (v: ReleaseFormValues) => {
    await checkCandidates(v.environment, v.application);
    const payload: ReleaseInput = {
      name: v.name.trim(),
      application: v.application.id,
      environment: v.environment.id,
      artifactId: v.artifactId,
      configVersionId: v.configVersionId,
      nodeIds: v.nodeIds,
      maxConcurrentDownloads: v.maxConcurrentDownloads || undefined,
      maxConcurrentInstalls: v.maxConcurrentInstalls || undefined,
      confirmEnvironment: prod.confirmEnvironment,
    };
    return createRelease(env, payload);
  }, {
    form,
    errorToast: false,
    invalidate: [releaseKeys.releases(env)],
    success: R.created,
    onSuccess: (created) => {
      setCreateOpen(false);
      form.resetFields();
      navigate(envHref(env, `release/releases/${enc(created.id)}`));
    },
  });

  const act = useAction(
    ({ id, action, confirmEnvironment }: { id: string; action: "cancel" | "retry" | "rollback"; confirmEnvironment?: string }) =>
      releaseAction(env, id, action, { confirmEnvironment }),
    {
      invalidate: [releaseKeys.releases(env)],
      onSuccess: (res, vars) => {
        if (vars.action !== "cancel" && res?.id) navigate(envHref(env, `release/releases/${enc(res.id)}`));
      },
    },
  );

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (query.data ?? []).filter((r) => {
      if (list.filters.status && r.status !== list.filters.status) return false;
      if (!kw) return true;
      return (
        r.name.toLowerCase().includes(kw) ||
        r.application.toLowerCase().includes(kw) ||
        r.artifactName.toLowerCase().includes(kw) ||
        r.artifactVersion.toLowerCase().includes(kw)
      );
    });
  }, [query.data, list.q, list.filters.status]);

  const handleSubmit = (values: ReleaseFormValues) => {
    if (submitRelease.isPending) return;
    if (prod.isProd) {
      // 确认框的输入框仍能收到回车。同一次确认只创建一个发布请求，失败后允许重试。
      let pending: Promise<ReleaseRecord> | undefined;
      void confirm({
        title: R.prodConfirmTitle(values.name.trim()),
        content: R.prodConfirmBody,
        okText: R.submit,
        ...prod.confirmProps,
        onOk: () => {
          pending ??= submitRelease.mutateAsync(values).finally(() => { pending = undefined; });
          return pending;
        },
      });
      return;
    }
    submitRelease.mutate(values);
  };

  const cols: Column<ReleaseRecord>[] = [
    {
      key: "name",
      title: R.cols.name,
      render: (_, r) => <NameLink to={envHref(env, `release/releases/${enc(r.id)}`)}>{r.name}</NameLink>,
    },
    { key: "app", title: R.cols.app, width: 140, render: (_, r) => <Mono>{r.application}</Mono> },
    { key: "env", title: R.cols.targetEnv, width: 112, render: (_, r) => <Tag>{r.environment}</Tag> },
    {
      key: "art",
      title: R.cols.artifact,
      render: (_, r) => (
        <Mono>
          {r.artifactName}@{r.artifactVersion}
        </Mono>
      ),
    },
    { key: "op", title: R.cols.op, width: 88, render: (_, r) => <Tag>{R.op[r.operation] ?? r.operation}</Tag> },
    { key: "cnt", title: R.cols.nodes, width: 84, align: "right", dataIndex: "nodeCount" },
    {
      key: "st",
      title: R.cols.status,
      width: 112,
      render: (_, r) => <StatusDot tone={releaseStatusTone(r.status)}>{ST[r.status] ?? r.status}</StatusDot>,
    },
    { key: "at", title: R.cols.createdAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
    {
      key: "ops",
      title: R.cols.actions,
      width: 210,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "det", label: R.detail, onClick: () => navigate(envHref(env, `release/releases/${enc(r.id)}`)) },
            canExec && (r.status === "queued" || r.status === "running")
              ? {
                  key: "cancel",
                  label: R.cancel,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: R.cancelTitle(r.name),
                      content: R.cancelBody,
                      okText: R.cancel,
                      danger: true,
                      onOk: () => act.mutateAsync({ id: r.id, action: "cancel" }),
                    }),
                }
              : false,
            canExec && (r.status === "failed" || r.status === "cancelled")
              ? {
                  key: "retry",
                  label: R.retry,
                  onClick: () => {
                    if (prod.isProd) {
                      void confirm({
                        title: R.prodRetryTitle(r.name),
                        content: R.prodRetryBody,
                        okText: R.retry,
                        ...prod.confirmProps,
                        onOk: () => act.mutateAsync({ id: r.id, action: "retry", confirmEnvironment: prod.confirmEnvironment }),
                      });
                      return;
                    }
                    void act.mutateAsync({ id: r.id, action: "retry" });
                  },
                }
              : false,
            canRollback && r.status === "succeeded"
              ? {
                  key: "rb",
                  label: R.rollback,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: prod.isProd ? R.prodRollbackTitle(r.name) : R.rollbackTitle(r.name),
                      content: prod.isProd ? R.prodRollbackBody : R.rollbackBody,
                      okText: R.rollback,
                      danger: true,
                      ...prod.confirmProps,
                      onOk: () => act.mutateAsync({ id: r.id, action: "rollback", confirmEnvironment: prod.confirmEnvironment }),
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ];

  return (
    <Card fill>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: R.search }}
        filters={[
          {
            key: "status",
            label: R.cols.status,
            value: list.filters.status,
            onChange: (v) => list.setFilter("status", v),
            options: ["queued", "running", "succeeded", "failed", "cancelled"].map((v) => ({ value: v, label: ST[v] })),
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={
          canExec ? (
            <Button
              type="primary"
              icon={<Plus size={15} />}
              onClick={() => {
                form.resetFields();
                submitRelease.reset();
                setCreateOpen(true);
              }}
            >
              {R.create}
            </Button>
          ) : undefined
        }
      />
      <DataTable<ReleaseRecord>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: R.noMatch } : { title: R.empty, description: R.emptyDesc }}
      />

      <FormDrawer
        open={createOpen}
        title={R.createTitle}
        size={720}
        submitText={R.submit}
        submitting={submitRelease.isPending}
        error={submitRelease.isError ? errorText(submitRelease.error) : undefined}
        onClose={() => { if (!submitRelease.isPending) setCreateOpen(false); }}
        onSubmit={() => form.submit()}
      >
        <Form form={form} layout="vertical" disabled={submitRelease.isPending} onFinish={handleSubmit} scrollToFirstError={{ focus: true }}>
          <Form.Item name="name" label={R.name} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Grid cols={2}>
            <EnvironmentCandidate env={env} field="application" />
            <EnvironmentCandidate env={env} field="environment" />
          </Grid>
          <Form.Item name="artifactId" label={R.artifact} rules={[{ required: true }]}>
            <Select
              showSearch
              optionFilterProp="label"
              options={(artifacts.data ?? []).map((a) => ({ value: a.id, label: `${a.name} · ${a.version}` }))}
            />
          </Form.Item>
          <Grid cols={2}>
            <Form.Item name="configId" label={R.config} rules={[{ required: true }]}>
              <Select
                showSearch
                optionFilterProp="label"
                onChange={() => form.setFieldValue("configVersionId", undefined)}
                options={(configs.data ?? []).map((c) => ({ value: c.id, label: c.name }))}
              />
            </Form.Item>
            <Form.Item name="configVersionId" label={R.configVersion} rules={[{ required: true }]}>
              <Select
                disabled={!pickedConfigId || submitRelease.isPending}
                // 历史接口的 id 是配置文件标识，发布需要该行的修订标识。
                options={(configVersions.data ?? []).map((cv) => ({
                  value: "versionId" in cv && typeof cv.versionId === "string" ? cv.versionId : cv.id,
                  label: `v${cv.version}`,
                }))}
              />
            </Form.Item>
          </Grid>
          <Form.Item name="nodeIds" label={R.nodes} rules={[{ required: true, message: R.needNodes }]}>
            <Select
              mode="multiple"
              showSearch
              optionFilterProp="label"
              options={(nodes.data ?? []).map((n) => ({ value: n.id, label: `${n.name} (${n.address} · ${n.environment})` }))}
            />
          </Form.Item>
          <Grid cols={2}>
            <Form.Item name="maxConcurrentDownloads" label={R.maxDownloads}>
              <InputNumber min={1} max={100} />
            </Form.Item>
            <Form.Item name="maxConcurrentInstalls" label={R.maxInstalls}>
              <InputNumber min={1} max={100} />
            </Form.Item>
          </Grid>
        </Form>
      </FormDrawer>
    </Card>
  );
}
