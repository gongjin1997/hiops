// 发布记录（docs/design/页面设计.md 7.12，P1）：应用发布列表、受控发布发起抽屉（含并发下载/安装限流与生产二次确认）、终止/重试/回滚。
import { useLayoutEffect, useRef, useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { Badge, Button, Col, Flex, Form, Input, InputNumber, Popover, Row, Select, Tag, Typography } from "antd";
import { ListFilter, Plus } from "lucide-react";
import { msg } from "@/i18n";
import { EnvironmentCandidate } from "@/components/EnvironmentCandidate/EnvironmentCandidate";
import { useCandidateCheck, type Selection } from "@/components/EnvironmentCandidate/api";
import { usePermissions } from "@/lib/auth";
import { envApi, envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useCursorPager, useListState, type ListStateApi } from "@/lib/list";
import { errorText, useAction } from "@/lib/query/action";
import { api, enc, newIdempotencyKey } from "@/lib/request/client";
import { labelOf, statusOptions } from "@/lib/status";
import {
  releaseAction,
  releaseKeys,
  type ReleaseInput,
  type ReleaseRecord,
} from "../api";

import { useAccess, type Access } from "../catalog/access";
import { Artifacts, Upload } from "../catalog/Artifacts";
import { Configs } from "../catalog/Configs";
import { check, formatName, useCatalog, valid, verifyRelease } from "../catalog/data";
import { ownerLabel } from "../catalog/ownership";
import L from "../catalog/messages.json";
import { NodePicker } from "../nodeSelection/Picker";
import T from "../nodeSelection/text.json";
import { useRecords } from "../records/read";
import { ConfirmProvider, CopyText, DataTable, ForbiddenState, FormDrawer, Mono, NameLink, Notice, Panel, RowActions, SearchInput, Status, Time, TIME_WIDTH, useConfirm, type Column } from "@/foundation";
import rs from "../release.module.css";
import { MAX_RELEASE_NODES } from "../nodeLimit";

const R = msg.release.releases;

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
  const s = useAccess(env);
  const [params] = useSearchParams();
  const list = useListState({ filterKeys: ["status", "application", "environment"] });
  if (!s) return <ForbiddenState />;
  const active = params.get("tab") || "records";
  const tabs = [
    { key: "records", label: L.records, to: "?tab=records" },
    ...(s.artifact ? [{ key: "artifacts", label: L.artifacts, to: "?tab=artifacts" }] : []),
    ...(s.config ? [{ key: "configs", label: L.configs, to: "?tab=configs" }] : []),
  ];
  return <ConfirmProvider key={s.key + active}>
    <Panel
      padding="none"
      tabs={{ items: tabs, active }}
    >
      {active === "records" ? <EnvironmentReleases s={s} list={list} key={JSON.stringify([list.q, list.filters])} /> :
        active === "artifacts" && s.artifact ? <Artifacts s={s} /> :
        active === "configs" && s.config ? <Configs s={s} /> : <ForbiddenState />}
    </Panel>
  </ConfirmProvider>;
}

function EnvironmentReleases({ s, list }: { s: Access; list: ListStateApi }) {
  const { env } = s;
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const confirm = useConfirm();

  const canExec = perms.has("release.release:execute");
  const canRollback = perms.has("release.release:rollback") || canExec;

  const [createOpen, setCreateOpen] = useState(false);
  const [form] = Form.useForm<ReleaseFormValues>();
  const pickedConfigId = Form.useWatch("configId", form);

  const query = useRecords(s, list);
  const pager = useCursorPager(list, query.error || query.isFetching ? undefined : query.data?.next);
  const pickedApplication = Form.useWatch("application", form);
  const pickedTarget = Form.useWatch("environment", form);
  const pickedArtifact = Form.useWatch("artifactId", form);
  const [chooser, setChooser] = useState(false);
  const [upload, setUpload] = useState(false);
  const catalog = useCatalog(s, createOpen, pickedApplication?.id, pickedTarget?.id, pickedConfigId);
  const { a: artifacts, n: nodes, v: configVersions } = catalog;
  const targetArtifact = !artifacts.error && artifacts.data?.find(a => a.id === pickedArtifact);
  const [outdated, setOutdated] = useState(false);
  const canPick = !outdated && !!pickedApplication && !!pickedTarget && !!targetArtifact && !catalog.failed && !catalog.busy;
  const checkCandidates = useCandidateCheck(env, createOpen && s.create);
  const request = useRef<AbortController | null>(null);
  const alive = useRef(true);
  useLayoutEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);
  const last = useRef<{ body: string; key: string } | null>(null);
  useLayoutEffect(() => {
    const controller = new AbortController();
    request.current = controller;
    return () => controller.abort();
  }, [createOpen]);
  const submitRelease = useAction(async (v: ReleaseFormValues) => {
    const signal = request.current?.signal;
    if (!signal || !createOpen || !s.create || !v.nodeIds.length ||
      v.nodeIds.join("\0") !== form.getFieldValue("nodeIds")?.join("\0") || catalog.busy || catalog.failed || v.configId !== catalog.chosen?.id ||
      !configVersions.data?.some(r => r.versionId === v.configVersionId)) throw new Error(L.invalid);
    check(s, signal);
    await checkCandidates(v.environment, v.application);
    const selected = artifacts.data?.find(r => r.id === v.artifactId);
    const payload: ReleaseInput = {
      ...(selected?.packageFormat ? { packageFormat: selected.packageFormat } : {}),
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
    try {
      await verifyRelease(s, payload, catalog.chosen, selected, signal, nodes.data);
    } catch (err) {
      if (!signal.aborted && s.current()) {
        setOutdated(true);
        form.setFieldValue("nodeIds", []);
      }
      throw err;
    }
    check(s, signal);
    const body = JSON.stringify(payload);
    if (last.current?.body !== body) last.current = { body, key: newIdempotencyKey() };
    const result = await api.post<ReleaseRecord>(envApi(env, "/releases"), payload, { signal, idempotencyKey: last.current.key });
    check(s, signal);
    if (!valid(result?.id) || result.projectId !== env || result.artifactId !== v.artifactId || result.configVersionId !== v.configVersionId ||
      result.application !== payload.application || result.environment !== payload.environment) throw new Error(L.unknown);
    return result;
  }, {
    form,
    errorToast: false,
    invalidate: [releaseKeys.releases(env)],
    success: R.created,
    onSuccess: (created) => {
      if (!s.current() || request.current?.signal.aborted) return;
      setCreateOpen(false);
      form.resetFields();
      navigate(envHref(env, `release/releases/${enc(created.id)}`));
    },
  });

  const act = useAction(
    ({ id, action, confirmEnvironment }: { id: string; action: "cancel" | "retry" | "rollback"; confirmEnvironment?: string }) =>
      alive.current && s.current() ? releaseAction(env, id, action, { confirmEnvironment }) : Promise.reject(new Error(L.denied)),
    {
      invalidate: [releaseKeys.releases(env)],
      onSuccess: (res, vars) => {
        if (alive.current && s.current() && vars.action !== "cancel" && res?.id) navigate(envHref(env, `release/releases/${enc(res.id)}`));
      },
    },
  );

  const rows = query.error ? [] : query.data?.items ?? [];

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
      ellipsis: true,
      render: (_, r) => <NameLink to={envHref(env, `release/releases/${enc(r.id)}`)}>{r.name}</NameLink>,
    },
    { key: "app", title: R.cols.app, width: 120, render: (_, r) => <Mono>{r.application}</Mono> },
    { key: "env", title: R.cols.targetEnv, width: 104, render: (_, r) => <Tag>{r.environment}</Tag> },
    {
      key: "art",
      title: R.cols.artifact,
      width: 180,
      defaultHidden: true,
      render: (_, r) => (
        <Mono>
          {r.artifactName}@{r.artifactVersion}
        </Mono>
      ),
    },
    { key: "config", title: L.configId, width: 148, defaultHidden: true, render: (_, r) => <CopyText value={r.configVersionId} head={6} /> },
    { key: "op", title: R.cols.op, width: 88, defaultHidden: true, render: (_, r) => <Tag>{labelOf(R.op, r.operation, "release.operation")}</Tag> },
    { key: "cnt", title: R.cols.nodes, width: 72, align: "right", dataIndex: "nodeCount" },
    {
      key: "st",
      title: R.cols.status,
      width: 108,
      render: (_, r) => <Status domain="release" value={r.status} />,
    },
    { key: "at", title: R.cols.createdAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.createdAt} /> },
    {
      key: "ops",
      title: R.cols.actions,
      width: 172,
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

  const extraFilterCount = (list.filters.application ? 1 : 0) + (list.filters.environment ? 1 : 0);

  return (
    <>
      <DataTable<ReleaseRecord>
        id="release.releases"
        variant="bare"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: L.nameSearch, width: 200 },
          moreFilters: (
            <Popover
              trigger="click"
              placement="bottomLeft"
              arrow={false}
              content={
                <Flex vertical gap={12}>
                  <Flex vertical gap={4}>
                    <Typography.Text type="secondary">{R.cols.app}</Typography.Text>
                    <SearchInput width="100%" value={list.filters.application ?? ""} placeholder={L.appFilter} onChange={v => list.setFilter("application", v.trim())} />
                  </Flex>
                  <Flex vertical gap={4}>
                    <Typography.Text type="secondary">{R.cols.targetEnv}</Typography.Text>
                    <SearchInput width="100%" value={list.filters.environment ?? ""} placeholder={L.targetFilter} onChange={v => list.setFilter("environment", v.trim())} />
                  </Flex>
                </Flex>
              }
            >
              <Button icon={<ListFilter size={16} aria-hidden />}>
                {msg.common.moreFilters}
                {extraFilterCount > 0 && <Badge count={extraFilterCount} size="small" color="var(--hi-color-primary)" />}
              </Button>
            </Popover>
          ),
          filters: [
            {
              key: "status",
              label: R.cols.status,
              value: list.filters.status,
              onChange: (v) => list.setFilter("status", v),
              options: statusOptions("release", ["queued", "running", "succeeded", "failed", "cancelled"]),
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: s.create ? (
            <Button
              type="primary"
              icon={<Plus size={15} />}
              onClick={() => {
                last.current = null;
                setChooser(false);
                setOutdated(false);
                form.resetFields();
                submitRelease.reset();
                setCreateOpen(true);
              }}
            >
              {R.create}
            </Button>
          ) : undefined,
        }}
        notice={
          <>
            {canExec && !s.create && <Notice>{L.access}</Notice>}
            {list.before && (query.isError || (!query.isFetching && !rows.length)) &&
              <Button onClick={() => list.setBefore(undefined)}>{L.first}</Button>}
          </>
        }
        cursor={pager}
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
        onSubmit={() => { if (!catalog.failed && !catalog.busy && !upload && !chooser) form.submit(); }}
      >
        <Form form={form} layout="vertical" disabled={submitRelease.isPending} onFinish={handleSubmit} onValuesChange={changed => {
          if ("application" in changed || "environment" in changed) {
            setOutdated(false);
            setChooser(false);
            form.setFieldsValue({ configId: undefined, configVersionId: undefined, nodeIds: [] });
          }
          if ("artifactId" in changed) form.setFieldValue("nodeIds", []);
        }} scrollToFirstError={{ focus: true }}>
          <div className={rs.formNotices}>
          {catalog.failed && <Notice type="error" action={<Button onClick={() => {
            setOutdated(false);
            form.setFieldsValue({ artifactId: undefined, configId: undefined, configVersionId: undefined, nodeIds: [] });
            void artifacts.refetch();
            void catalog.c.refetch();
            if (pickedTarget && pickedApplication) void nodes.refetch();
          }}>{L.retry}</Button>}>{nodes.error ? T.failed : L.read}</Notice>}
          {outdated && <Notice type="warning">{T.stale}</Notice>}
          {catalog.busy && <Notice>{L.busy}</Notice>}
          {!catalog.busy && !catalog.failed && (!artifacts.data?.length || (pickedApplication && pickedTarget && (!catalog.visible.length || !nodes.data?.length))) &&
            <Notice type="warning">{L.missing}</Notice>}
          </div>
          <Form.Item name="name" label={R.name} rules={[{ required: true, whitespace: true }]}>
            <Input />
          </Form.Item>
          <Row gutter={[24, 16]}>
            <Col xs={24} lg={12}><EnvironmentCandidate env={env} field="application" /></Col>
            <Col xs={24} lg={12}><EnvironmentCandidate env={env} field="environment" /></Col>
          </Row>
          <Form.Item name="artifactId" label={R.artifact}
            extra={s.upload && <Button type="link" disabled={submitRelease.isPending || catalog.failed} onClick={() => setUpload(true)}>{L.upload}</Button>} rules={[{ required: true }]}>
            <Select
              showSearch
              optionFilterProp="label"
              disabled={artifacts.isFetching || artifacts.isError || submitRelease.isPending}
              options={(artifacts.error ? [] : artifacts.data ?? []).map((a) => ({ value: a.id, label: [a.name, a.version, formatName(a.packageFormat)].filter(Boolean).join(" · ") }))}
            />
          </Form.Item>
          <Row gutter={[24, 16]}>
            <Col xs={24} lg={12}><Form.Item name="configId" label={R.config} rules={[{ required: true }]}>
              <Select
                showSearch
                optionFilterProp="label"
                onChange={() => form.setFieldValue("configVersionId", undefined)}
                disabled={!pickedTarget || !pickedApplication || submitRelease.isPending || catalog.c.isFetching}
                options={catalog.visible.map((c) => ({ value: c.id, label: [c.name, ownerLabel(c)].join(" · ") }))}
              />
            </Form.Item></Col>
            <Col xs={24} lg={12}><Form.Item name="configVersionId" label={R.configVersion} rules={[{ required: true }]}>
              <Select
                disabled={!catalog.chosen || configVersions.isFetching || configVersions.isError || submitRelease.isPending}
                // 历史接口的 id 是配置文件标识，发布需要该行的修订标识。
                options={(configVersions.data ?? []).map((cv) => ({
                  value: cv.versionId,
                  label: `v${cv.version}`,
                }))}
              />
            </Form.Item></Col>
          </Row>
          <Form.Item name="nodeIds" label={R.nodes} rules={[{ required: true, type: "array", min: 1, max: MAX_RELEASE_NODES, message: T.limit }]}
            extra={<>
              <Button type="link" disabled={!canPick || submitRelease.isPending} onClick={() => setChooser(true)}>{T.choose}</Button>
              <Button type="link" disabled={!pickedTarget || !pickedApplication || submitRelease.isPending || nodes.isFetching}
                onClick={() => { form.setFieldValue("nodeIds", []); setOutdated(false); void nodes.refetch(); }}>{T.refetch}</Button>
              {!pickedApplication || !pickedTarget || !targetArtifact ? T.missing : null}
            </>}>
            <Select
              mode="multiple"
              maxCount={MAX_RELEASE_NODES}
              disabled={!canPick || submitRelease.isPending}
              showSearch
              optionFilterProp="label"
              options={(outdated || nodes.error || nodes.isFetching ? [] : nodes.data ?? []).map((n) => ({ value: n.id, label: `${n.name} (${n.address} · ${n.environment})` }))}
            />
          </Form.Item>
          <Row gutter={[24, 16]}>
            <Col xs={24} lg={12}><Form.Item name="maxConcurrentDownloads" label={R.maxDownloads}>
              <InputNumber controls={false} min={1} max={100} style={{ width: "100%" }} />
            </Form.Item></Col>
            <Col xs={24} lg={12}><Form.Item name="maxConcurrentInstalls" label={R.maxInstalls}>
              <InputNumber controls={false} min={1} max={100} style={{ width: "100%" }} />
            </Form.Item></Col>
          </Row>
        </Form>
      </FormDrawer>
      {upload && <Upload s={s} close={() => setUpload(false)} choose={id => form.setFieldsValue({ artifactId: id, nodeIds: [] })} />}
      {chooser && createOpen && canPick && pickedApplication && pickedTarget && targetArtifact && <NodePicker
        key={JSON.stringify([pickedApplication.id, pickedTarget.id, targetArtifact.id])}
        rows={nodes.data ?? []} artifact={targetArtifact} application={pickedApplication.id} target={pickedTarget.id}
        initial={form.getFieldValue("nodeIds") ?? []} cancel={() => setChooser(false)}
        confirm={ids => {
          setChooser(false);
          if (s.current()) form.setFieldValue("nodeIds", ids);
        }} />}
    </>
  );
}
