// 服务目录（DESIGN.md 7.10，P2/P3）：按产品版本展示分层服务清单（M1/M2/M3）、检查项配置及现网实例台账（支持推断、确认、漂移检查）。
// 左栏是侧栏列表（版本下拉 + 搜索 + 按层级分组）；没有版本或服务时只在右栏放一个空态，带下一步。
import { useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { App as AntdApp, Button, Select, Tooltip } from "antd";
import { msg } from "@/i18n";
import { CardBody, CardHead, Pane, SplitCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { CopyText, Mono, Time } from "@/components/Display/Display";
import { Descriptions } from "@/components/Info/Info";
import { HStack, VStack } from "@/components/Layout/Layout";
import { useConfirm } from "@/components/Overlay/Confirm";
import { EmptyState } from "@/components/States/States";
import { StatusDot, StatusTag, Tag } from "@/components/Status/Status";
import { LocalTabs } from "@/components/Tabs/Tabs";
import { SideList, type SideGroup } from "@/components/SideList/SideList";
import { useManifestCluster } from "@/lib/env/manifestCluster";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { formatTime } from "@/lib/format";
import { useAction } from "@/lib/query/action";
import {
  acknowledgeInventoryExternalEvents,
  bootstrapInferredInventory,
  confirmInferredInventory,
  deliveryKeys,
  runK8sDriftCheck,
  useEnvVersions,
  useLiveInventory,
  useProductVersion,
  type CheckSpec,
  type LiveInventoryEntry,
  type ServiceSpec,
} from "../api";
import { checkStatusTone, tierOrder } from "../util";
import s from "../delivery.module.css";

const C = msg.delivery.catalog;
const V = msg.delivery.versions;

export function ServiceCatalogPage() {
  const env = useRequiredEnvId();
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const canWrite = perms.has("delivery.project:write");
  const canExec = perms.has("delivery.project:execute");
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();

  const cluster = useManifestCluster(env);
  const versions = useEnvVersions(env);
  const [selectedVersionId, setSelectedVersionId] = useState("");
  const activeVersionId = versions.data?.find((v) => v.id === selectedVersionId)?.id ?? versions.data?.[0]?.id ?? "";
  const version = useProductVersion(activeVersionId || undefined);
  const product = version.data?.product ?? "";

  const [q, setQ] = useState("");
  const [selectedService, setSelectedService] = useState("");
  const [detailTab, setDetailTab] = useState("basic");

  const services = useMemo(() => {
    const kw = q.trim().toLowerCase();
    return [...(version.data?.services ?? [])]
      .sort((a, b) => tierOrder(a.tier) - tierOrder(b.tier) || a.name.localeCompare(b.name))
      .filter((sv) => !kw || sv.name.toLowerCase().includes(kw) || sv.app.toLowerCase().includes(kw));
  }, [version.data, q]);

  const activeSpec: ServiceSpec | undefined = services.find((sv) => sv.name === selectedService) ?? services[0];
  const showContainer = cluster.ready && activeSpec?.deployMode === "container";
  const tierGroups: SideGroup[] = useMemo(() => {
    const by = new Map<string, ServiceSpec[]>();
    for (const sv of services) by.set(sv.tier, [...(by.get(sv.tier) ?? []), sv]);
    return [...by.entries()].map(([tier, list]) => ({
      label: tier,
      items: list.map((sv) => ({ key: sv.name, label: sv.name, hint: sv.app, title: msg.common.withNote(sv.name, sv.app) })),
    }));
  }, [services]);
  const inventory = useLiveInventory(env, product, "", !!env);

  const svcInstances = useMemo(
    () => (inventory.data ?? []).filter((it) => !activeSpec || it.serviceName === activeSpec.name),
    [inventory.data, activeSpec],
  );

  const bootstrap = useAction(() => bootstrapInferredInventory(env), {
    invalidate: [deliveryKeys.inventory(env, product, "")],
    onSuccess: (res) => void message.success(C.bootstrapped(res.inserted)),
  });
  const confirmEntry = useAction(({ serviceName, targetKey }: { serviceName: string; targetKey: string }) => confirmInferredInventory(env, serviceName, targetKey), {
    invalidate: [deliveryKeys.inventory(env, product, "")],
    success: C.confirmed,
  });
  const ackExternal = useAction((targetKey: string) => acknowledgeInventoryExternalEvents(env, targetKey), {
    invalidate: [deliveryKeys.inventory(env, product, "")],
    success: C.acknowledgedExternal,
  });
  const k8sDrift = useAction((serviceName: string) => runK8sDriftCheck(env, serviceName), {
    invalidate: [deliveryKeys.inventory(env, product, "")],
    onSuccess: (res) => void message.info(C.k8sDriftResult(res.checkedObjects, res.driftedCount)),
  });

  const checkCols: Column<CheckSpec>[] = [
    { key: "n", title: C.checkCols.name, dataIndex: "name" },
    { key: "k", title: C.checkCols.kind, width: 100, render: (_, r) => <Tag>{C.checkKind[r.kind] ?? r.kind}</Tag> },
    { key: "ex", title: C.checkCols.execution, width: 96, render: (_, r) => C.execution[r.execution] ?? r.execution },
    { key: "t", title: C.checkCols.target, render: (_, r) => <Mono>{r.target}</Mono> },
    { key: "exp", title: C.checkCols.expect, width: 120, render: (_, r) => (r.expectedCode ? <Mono>{String(r.expectedCode)}</Mono> : r.expectedContent || msg.common.empty) },
    {
      key: "tm",
      title: C.timing,
      width: 220,
      render: (_, r) => C.timingValue(r.startupWaitSeconds ?? 0, r.intervalSeconds ?? 5, r.timeoutSeconds ?? 10),
    },
  ];

  const instCols: Column<LiveInventoryEntry>[] = [
    { key: "tgt", title: C.instanceCols.target, render: (_, r) => <Mono>{r.targetKey}</Mono> },
    { key: "kind", title: C.instanceCols.kind, width: 80, render: (_, r) => <Tag>{C.kind[r.targetKind] ?? r.targetKind}</Tag> },
    { key: "ver", title: C.instanceCols.version, width: 108, render: (_, r) => <Mono>{r.version}</Mono> },
    { key: "tpl", title: C.instanceCols.template, width: 132, render: (_, r) => (r.templateRef ? <Mono>{r.templateRef}</Mono> : msg.common.empty) },
    { key: "art", title: C.instanceCols.artifact, width: 150, render: (_, r) => <CopyText value={r.artifactDigest} /> },
    {
      key: "chk",
      title: C.instanceCols.lastCheck,
      width: 140,
      render: (_, r) =>
        r.lastCheckStatus ? (
          <StatusDot tone={checkStatusTone(r.lastCheckStatus)}>{msg.delivery.run.check[r.lastCheckStatus] ?? r.lastCheckStatus}</StatusDot>
        ) : (
          <Time value={r.lastCheckAt} />
        ),
    },
    {
      key: "src",
      title: C.instanceCols.source,
      width: 170,
      render: (_, r) => (
        <HStack gap={8}>
          <StatusDot tone={r.sourceStatus === "verified" ? "success" : "warning"}>{C.source[r.sourceStatus] ?? r.sourceStatus}</StatusDot>
          {(r.externalChanges ?? 0) > 0 && (
            <Tooltip
              title={
                <VStack gap={4}>
                  {(r.recentExternalEvents ?? []).slice(0, 3).map((ev) => (
                    <span key={ev.id}>
                      {C.externalEventLine(C.externalSource[ev.sourceKind] ?? ev.sourceKind, formatTime(ev.at), ev.actor || msg.common.empty)}
                    </span>
                  ))}
                </VStack>
              }
            >
              <span>
                <StatusTag tone="warning">{C.externalChangesBadge}</StatusTag>
              </span>
            </Tooltip>
          )}
        </HStack>
      ),
    },
    {
      key: "ops",
      title: C.instanceCols.actions,
      width: 132,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite && r.sourceStatus === "inferred"
              ? {
                  key: "confirm",
                  label: C.confirm,
                  onClick: () =>
                    void confirm({
                      title: C.confirmTitle(r.serviceName, r.targetKey),
                      okText: C.confirm,
                      onOk: () => confirmEntry.mutateAsync({ serviceName: r.serviceName, targetKey: r.targetKey }),
                    }),
                }
              : false,
            canExec && (r.externalChanges ?? 0) > 0
              ? {
                  key: "ackExternal",
                  label: C.acknowledgeExternal,
                  onClick: () =>
                    void confirm({
                      title: C.acknowledgeExternalTitle(r.targetKey),
                      okText: C.acknowledgeExternal,
                      onOk: () => ackExternal.mutateAsync(r.targetKey),
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ];

  return (
    <SplitCard>
      <Pane width="side">
        <SideList
          label={C.listLabel}
          head={
            <Select
              placeholder={C.version}
              aria-label={C.version}
              value={activeVersionId || undefined}
              onChange={(v) => { setSelectedVersionId(v); setSelectedService(""); }}
              options={(versions.data ?? []).map((v) => ({ value: v.id, label: `${v.product} · ${v.version}` }))}
              notFoundContent={C.noVersionShort}
            />
          }
          search={{ value: q, onChange: setQ, placeholder: C.search }}
          groups={tierGroups}
          selected={activeSpec?.name}
          onSelect={setSelectedService}
          empty={!activeVersionId ? C.noVersionShort : q ? C.noMatch : C.empty}
        />
      </Pane>

      <Pane>
        {!activeSpec ? (
          <div className={s.pad}>
            {!activeVersionId ? (
              <EmptyState
                title={C.noVersionShort}
                description={C.noVersion}
                action={<Button type="primary" onClick={() => navigate(envHref(env, "delivery/versions"))}>{C.goVersions}</Button>}
              />
            ) : (
              <EmptyState title={q ? C.noMatch : C.empty} description={q ? undefined : C.emptyDesc} />
            )}
          </div>
        ) : (
          <>
            <CardHead title={activeSpec.name} sub={activeSpec.app} line />
            <LocalTabs
              label={C.tabs.basic}
              active={detailTab}
              onChange={setDetailTab}
              items={[
                { key: "basic", label: C.tabs.basic },
                { key: "checks", label: C.tabs.checks, count: activeSpec.checks?.length },
                { key: "instances", label: C.tabs.instances, count: svcInstances.length },
              ]}
            />
            <CardBody scroll>
              {detailTab === "basic" && (
                <VStack gap={16}>
                  <Descriptions
                    items={[
                      { label: C.facts.name, value: activeSpec.name },
                      { label: C.facts.app, value: <Mono>{activeSpec.app}</Mono> },
                      { label: C.facts.tier, value: <Tag>{activeSpec.tier}</Tag> },
                      ...(activeSpec.deployMode !== "container" || showContainer ? [{ label: C.facts.mode, value: V.mode[activeSpec.deployMode] ?? activeSpec.deployMode }] : []),
                      { label: C.facts.template, value: activeSpec.templateRef ? <Mono>{activeSpec.templateRef}</Mono> : msg.common.empty },
                      { label: C.facts.replicas, value: String(activeSpec.defaultReplicas) },
                      { label: C.facts.timeout, value: C.seconds(activeSpec.deployTimeoutSeconds) },
                      { label: C.cols.depends, value: (activeSpec.dependsOn ?? []).join(", ") || msg.common.empty },
                    ]}
                  />
                </VStack>
              )}
              {detailTab === "checks" && (
                <DataTable<CheckSpec>
                  columns={checkCols}
                  data={activeSpec.checks ?? []}
                  rowKey={(r) => `${r.kind}:${r.name}`}
                  query={version}
                  empty={{ title: C.checksEmpty }}
                />
              )}
              {detailTab === "instances" && (canWrite || (canExec && showContainer)) && (
                <HStack justify="end" className={s.tabTools}>
                  {canWrite && (
                    <Button loading={bootstrap.isPending} onClick={() => void bootstrap.mutateAsync()}>
                      {C.bootstrap}
                    </Button>
                  )}
                  {canExec && showContainer && (
                    <Button loading={k8sDrift.isPending} onClick={() => void k8sDrift.mutateAsync(activeSpec.name)}>
                      {C.k8sDriftCheck}
                    </Button>
                  )}
                </HStack>
              )}
              {detailTab === "instances" && (
                <DataTable<LiveInventoryEntry>
                  columns={instCols}
                  data={svcInstances}
                  rowKey={(r) => `${r.serviceName}:${r.targetKey}`}
                  query={inventory}
                  empty={{ title: C.instancesEmpty }}
                />
              )}
            </CardBody>
          </>
        )}
      </Pane>
    </SplitCard>
  );
}
