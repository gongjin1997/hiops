// 工程参数（DESIGN.md 7.10，P1）：部署规划（使用共享 HostPicker）、环境参数、服务参数、结构化规格参数（D26）、证书到期、参数历史。
import { useMemo, useState } from "react";
import { useNavigate, useParams } from "react-router";
import { App, Button, DatePicker, Form, Input, InputNumber, Select, Skeleton, Switch } from "antd";
import type { Dayjs } from "dayjs";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardBody } from "@/components/Card/Card";
import { useConfirm } from "@/components/Overlay/Confirm";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { CopyText, Mono, Time } from "@/components/Display/Display";
import { HostPicker } from "@/components/HostPicker/HostPicker";
import { HStack, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer } from "@/components/Overlay/Forms";
import { EmptyState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { CardTabs } from "@/components/Tabs/Tabs";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import {
  deleteDeliveryGlobalParam,
  deleteDeliveryServiceParam,
  deliveryKeys,
  revealDeliveryGlobalParam,
  revealDeliveryServiceParam,
  saveDeliveryGlobalParam,
  saveDeliveryServiceParam,
  saveSitePlan,
  upsertSiteCert,
  useDeliveryGlobalParams,
  useDeliveryParamHistory,
  useDeliveryServiceParams,
  useDynamicGroupOptions,
  useEnvVersions,
  useProductVersion,
  useRunningSpecs,
  useSiteCerts,
  useSitePlan,
  type GlobalParamItem,
  type ParamHistoryEntry,
  type ParamValueView,
  type ServiceBinding,
  type ServiceParamItem,
  type SiteCertificate,
} from "../api";
import { certStatusTone, formatSpecQuantity, parseSpecQuantity } from "../util";
import s from "../delivery.module.css";

const P = msg.delivery.params;
const V = msg.delivery.versions;

export function ParamsPage() {
  const env = useRequiredEnvId();
  const { tab = "plan" } = useParams<{ tab?: string }>();
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const canWrite = perms.has("delivery.param:write");
  const confirm = useConfirm();
  const { modal } = App.useApp();

  const versions = useEnvVersions(env);
  const [selectedVersionId, setSelectedVersionId] = useState<string>("");
  const activeVersionId = selectedVersionId || versions.data?.[0]?.id || "";
  const versionDetail = useProductVersion(activeVersionId || undefined);
  const product = versionDetail.data?.product ?? versions.data?.find((v) => v.id === activeVersionId)?.product ?? "";

  const plan = useSitePlan(env, product, activeVersionId, !!activeVersionId);
  const certs = useSiteCerts(env, tab === "certs");
  const runningSpecs = useRunningSpecs(env, product, tab === "spec" && !!product);
  const dynamicGroups = useDynamicGroupOptions(env);
  const globalParams = useDeliveryGlobalParams(env, tab === "environment");
  const serviceParams = useDeliveryServiceParams(env, tab === "service");

  const [search, setSearch] = useState("");
  const [svcFilter, setSvcFilter] = useState<string | undefined>(undefined);
  const [histCat, setHistCat] = useState<string>("");
  const [histQ, setHistQ] = useState("");
  const paramHistory = useDeliveryParamHistory(env, histCat, histQ, tab === "history");

  const [editCustom, setEditCustom] = useState<{
    kind: "global" | "service";
    id?: string;
    key?: string;
    sensitive?: boolean;
  } | null>(null);
  const [customForm] = Form.useForm<{
    appid: string;
    mapping?: string;
    key: string;
    value: string;
    description?: string;
    sensitive?: boolean;
  }>();
  const [editBinding, setEditBinding] = useState<{ serviceName: string; current?: ServiceBinding } | null>(null);
  const [bindingHosts, setBindingHosts] = useState<string[]>([]);
  const [bindingForm] = Form.useForm<{ targetEnvironment: string; dynamicGroupId?: string; replicas: number; port?: number; workPath?: string }>();

  const [editParam, setEditParam] = useState<{ key: string; scope: string; service?: string; sensitive: boolean; value?: string } | null>(null);
  const [paramForm] = Form.useForm<{ value: string }>();

  const [editSpec, setEditSpec] = useState<{ serviceName: string; current?: ServiceBinding } | null>(null);
  const [specForm] = Form.useForm<{
    cpuApplyAmt?: number | null;
    cpuApplyUnit: string;
    cpuLimitAmt?: number | null;
    cpuLimitUnit: string;
    memApplyAmt?: number | null;
    memApplyUnit: string;
    memLimitAmt?: number | null;
    memLimitUnit: string;
  }>();

  const [certOpen, setCertOpen] = useState(false);
  const [certForm] = Form.useForm<{ name: string; serviceName?: string; subject?: string; expiresAt?: Dayjs }>();

  const savePlan = useAction(
    (payload: Parameters<typeof saveSitePlan>[1]) => saveSitePlan(env, payload),
    {
      invalidate: [deliveryKeys.sitePlan(env, product, activeVersionId), [env, "delivery", "param-history"]],
      success: P.saved,
      onSuccess: () => {
        setEditBinding(null);
        setEditParam(null);
        setEditSpec(null);
      },
    },
  );

  const saveCert = useAction(
    (v: { name: string; serviceName?: string; subject?: string; expiresAt: string }) => upsertSiteCert(env, v),
    {
      invalidate: [deliveryKeys.certs(env), deliveryKeys.sitePlan(env, product, activeVersionId)],
      success: P.certSaved,
      form: certForm,
      onSuccess: () => {
        setCertOpen(false);
        certForm.resetFields();
      },
    },
  );

  const saveCustomGlobal = useAction(
    (v: { id?: string; appid: string; key: string; value: string; description?: string; sensitive?: boolean }) =>
      saveDeliveryGlobalParam(env, v.id, {
        appid: v.appid,
        key: v.key,
        value: v.value,
        description: v.description,
        sensitive: v.sensitive,
      }),
    {
      invalidate: [deliveryKeys.globalParams(env), [env, "delivery", "param-history"]],
      success: P.saved,
      form: customForm,
      onSuccess: () => {
        setEditCustom(null);
        customForm.resetFields();
      },
    },
  );

  const saveCustomService = useAction(
    (v: { id?: string; appid: string; mapping: string; key: string; value: string; description?: string; sensitive?: boolean }) =>
      saveDeliveryServiceParam(env, v.id, {
        appid: v.appid,
        mapping: v.mapping,
        key: v.key,
        value: v.value,
        description: v.description,
        sensitive: v.sensitive,
      }),
    {
      invalidate: [deliveryKeys.serviceParams(env), [env, "delivery", "param-history"]],
      success: P.saved,
      form: customForm,
      onSuccess: () => {
        setEditCustom(null);
        customForm.resetFields();
      },
    },
  );

  const delGlobal = useAction((id: string) => deleteDeliveryGlobalParam(env, id), {
    invalidate: [deliveryKeys.globalParams(env), [env, "delivery", "param-history"]],
    success: P.deleted,
  });

  const delService = useAction((id: string) => deleteDeliveryServiceParam(env, id), {
    invalidate: [deliveryKeys.serviceParams(env), [env, "delivery", "param-history"]],
    success: P.deleted,
  });

  const revealGlobal = useAction((id: string) => revealDeliveryGlobalParam(env, id), {
    onSuccess: (res) => {
      modal.info({ title: P.revealTitle(res.key), content: <CopyText value={res.value} /> });
    },
  });

  const revealService = useAction((id: string) => revealDeliveryServiceParam(env, id), {
    onSuccess: (res) => {
      modal.info({ title: P.revealTitle(res.key), content: <CopyText value={res.value} /> });
    },
  });

  const bindingBySvc = useMemo(() => new Map((plan.data?.bindings ?? []).map((b) => [b.serviceName, b])), [plan.data]);
  const runningBySvc = useMemo(() => new Map((runningSpecs.data ?? []).map((r) => [r.serviceName, r])), [runningSpecs.data]);
  const groupNameById = useMemo(() => new Map((dynamicGroups.data ?? []).map((g) => [g.id, g.name])), [dynamicGroups.data]);

  const services = useMemo(() => versionDetail.data?.services ?? [], [versionDetail.data]);

  const openBindingEditor = (serviceName: string, defaultReplicas: number) => {
    const cur = bindingBySvc.get(serviceName);
    bindingForm.setFieldsValue({
      targetEnvironment: cur?.targetEnvironment || "production",
      dynamicGroupId: cur?.dynamicGroupId || undefined,
      replicas: cur?.replicas || defaultReplicas || 1,
      port: cur?.port || undefined,
      workPath: cur?.workPath || "",
    });
    setBindingHosts(cur?.hosts ?? []);
    setEditBinding({ serviceName, current: cur });
  };

  const submitBinding = async () => {
    if (!editBinding) return;
    const v = await bindingForm.validateFields();
    const cur = editBinding.current;
    const next: ServiceBinding = {
      ...(cur ?? { product, serviceName: editBinding.serviceName, targetEnvironment: "production", hosts: [], replicas: 1 }),
      product,
      serviceName: editBinding.serviceName,
      targetEnvironment: v.targetEnvironment,
      hosts: bindingHosts,
      dynamicGroupId: v.dynamicGroupId || "",
      replicas: Number(v.replicas || 1),
      port: Number(v.port || 0),
      workPath: (v.workPath ?? "").trim(),
    };
    await savePlan.mutateAsync({ product, versionId: activeVersionId, bindings: [next] });
  };

  const openSpecEditor = (serviceName: string) => {
    const cur = bindingBySvc.get(serviceName);
    const sp = cur?.spec ?? {};
    const ca = parseSpecQuantity(sp.cpuApply ?? sp.cpuRequest, "m");
    const cl = parseSpecQuantity(sp.cpuLimit, "core");
    const ma = parseSpecQuantity(sp.memoryApply ?? sp.memoryRequest, "Gi");
    const ml = parseSpecQuantity(sp.memoryLimit, "Gi");
    specForm.setFieldsValue({
      cpuApplyAmt: ca.amount,
      cpuApplyUnit: ca.unit || "m",
      cpuLimitAmt: cl.amount,
      cpuLimitUnit: cl.unit || "core",
      memApplyAmt: ma.amount,
      memApplyUnit: ma.unit || "Gi",
      memLimitAmt: ml.amount,
      memLimitUnit: ml.unit || "Gi",
    });
    setEditSpec({ serviceName, current: cur });
  };

  const submitSpec = async () => {
    if (!editSpec) return;
    const v = await specForm.validateFields();
    const cur = editSpec.current;
    const spec: Record<string, string> = { ...(cur?.spec ?? {}) };
    const setOrDel = (k: string, val: string) => {
      if (val) spec[k] = val;
      else delete spec[k];
    };
    setOrDel("cpuApply", formatSpecQuantity(v.cpuApplyAmt, v.cpuApplyUnit));
    setOrDel("cpuLimit", formatSpecQuantity(v.cpuLimitAmt, v.cpuLimitUnit));
    setOrDel("memoryApply", formatSpecQuantity(v.memApplyAmt, v.memApplyUnit));
    setOrDel("memoryLimit", formatSpecQuantity(v.memLimitAmt, v.memLimitUnit));
    const next: ServiceBinding = {
      ...(cur ?? { product, serviceName: editSpec.serviceName, targetEnvironment: "production", hosts: [], replicas: 1 }),
      product,
      serviceName: editSpec.serviceName,
      spec,
    };
    await savePlan.mutateAsync({ product, versionId: activeVersionId, bindings: [next] });
  };

  const mergedParams = useMemo(() => {
    const targetScope = tab === "environment" ? "environment" : "service";
    const kw = search.trim().toLowerCase();
    const valueMap = new Map<string, ParamValueView>();
    for (const p of plan.data?.parameters ?? []) {
      valueMap.set(`${p.scope}:${p.service ?? ""}:${p.key}`, p);
    }
    const defs = (versionDetail.data?.parameters ?? []).filter((d) => d.scope === targetScope);
    const rows = defs.map((d) => {
      const val = valueMap.get(`${d.scope}:${d.service ?? ""}:${d.key}`);
      return {
        key: d.key,
        scope: d.scope,
        service: d.service ?? "",
        value: val?.value ?? d.defaultValue ?? "",
        sensitive: !!d.sensitive || !!val?.sensitive,
        hasValue: val ? val.hasValue : !!d.defaultValue,
        generated: !!val?.generated,
        updatedAt: val?.updatedAt,
      };
    });
    return rows.filter((r) => {
      if (targetScope === "service" && svcFilter && r.service !== svcFilter) return false;
      if (!kw) return true;
      return r.key.toLowerCase().includes(kw) || r.service.toLowerCase().includes(kw);
    });
  }, [tab, plan.data, versionDetail.data, search, svcFilter]);

  const base = envHref(env, "delivery/params");

  const versionPicker = (
    <Select
      className={s.selectWide}
      placeholder={P.versionPick}
      value={activeVersionId || undefined}
      onChange={setSelectedVersionId}
      options={(versions.data ?? []).map((v) => ({ value: v.id, label: `${v.product} · ${v.version}` }))}
    />
  );

  const paramCols: Column<ParamValueView>[] = [
    { key: "k", title: P.paramCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
    ...(tab === "service" ? [{ key: "svc", title: P.paramCols.service, width: 150, dataIndex: "service" as const }] : []),
    {
      key: "val",
      title: P.paramCols.value,
      render: (_, r) =>
        r.sensitive ? (
          <StatusDot tone={r.hasValue ? "success" : "neutral"}>{r.hasValue ? P.sensitive : P.notSet}</StatusDot>
        ) : r.value ? (
          <Mono>{r.value}</Mono>
        ) : (
          <span className={s.muted}>{P.notSet}</span>
        ),
    },
    {
      key: "src",
      title: P.paramCols.source,
      width: 132,
      render: (_, r) => (r.generated ? <Tag>{P.generated}</Tag> : msg.common.empty),
    },
    { key: "upd", title: P.paramCols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: P.paramCols.actions,
      width: 100,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite && !r.generated
              ? {
                  key: "edit",
                  label: P.edit,
                  onClick: () => {
                    paramForm.setFieldsValue({ value: r.sensitive ? "" : r.value ?? "" });
                    setEditParam({ key: r.key, scope: r.scope, service: r.service, sensitive: r.sensitive, value: r.value });
                  },
                }
              : false,
          ]}
        />
      ),
    },
  ];

  const openNewCustomParam = (kind: "global" | "service") => {
    customForm.resetFields();
    customForm.setFieldsValue({ appid: env, mapping: svcFilter || services[0]?.name || "", sensitive: false });
    setEditCustom({ kind });
  };

  const openEditGlobalParam = (item: GlobalParamItem) => {
    customForm.setFieldsValue({
      appid: item.appid === "ALL" ? "ALL" : env,
      key: item.key,
      value: item.sensitive ? "" : item.value ?? "",
      description: item.description ?? "",
      sensitive: item.sensitive,
    });
    setEditCustom({ kind: "global", id: item.id, key: item.key, sensitive: item.sensitive });
  };

  const openEditServiceParam = (item: ServiceParamItem) => {
    customForm.setFieldsValue({
      appid: item.appid === "ALL" ? "ALL" : env,
      mapping: item.mapping,
      key: item.key,
      value: item.sensitive ? "" : item.value ?? "",
      description: item.description ?? "",
      sensitive: item.sensitive,
    });
    setEditCustom({ kind: "service", id: item.id, key: item.key, sensitive: item.sensitive });
  };

  const filteredGlobalParams = useMemo(() => {
    const kw = search.trim().toLowerCase();
    return (globalParams.data ?? []).filter(
      (r) => !kw || r.key.toLowerCase().includes(kw) || (r.description ?? "").toLowerCase().includes(kw),
    );
  }, [globalParams.data, search]);

  const filteredServiceParams = useMemo(() => {
    const kw = search.trim().toLowerCase();
    return (serviceParams.data ?? []).filter((r) => {
      if (svcFilter && r.mapping !== svcFilter) return false;
      if (!kw) return true;
      return r.key.toLowerCase().includes(kw) || r.mapping.toLowerCase().includes(kw);
    });
  }, [serviceParams.data, search, svcFilter]);

  const globalCols: Column<GlobalParamItem>[] = [
    { key: "k", title: P.paramCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
    {
      key: "app",
      title: P.paramScopeApp,
      width: 112,
      render: (_, r) => <Tag>{r.appid === "ALL" ? P.scopeAllEnvs : P.scopeCurrentEnv}</Tag>,
    },
    {
      key: "val",
      title: P.paramCols.value,
      render: (_, r) =>
        r.sensitive ? (
          <StatusDot tone={r.hasValue ? "success" : "neutral"}>{r.hasValue ? P.sensitive : P.notSet}</StatusDot>
        ) : r.value ? (
          <Mono>{r.value}</Mono>
        ) : (
          <span className={s.muted}>{P.notSet}</span>
        ),
    },
    { key: "desc", title: P.paramDesc, ellipsis: true, render: (_, r) => r.description || msg.common.empty },
    { key: "upd", title: P.paramCols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: P.paramCols.actions,
      width: 196,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite && r.sensitive && r.hasValue
              ? { key: "rev", label: P.reveal, onClick: () => void revealGlobal.mutateAsync(r.id) }
              : false,
            canWrite ? { key: "ed", label: P.edit, onClick: () => openEditGlobalParam(r) } : false,
            canWrite
              ? {
                  key: "del",
                  label: msg.common.delete,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: P.deleteParamTitle(r.key),
                      content: P.deleteParamBody,
                      danger: true,
                      okText: msg.common.delete,
                      onOk: async () => {
                        await delGlobal.mutateAsync(r.id);
                      },
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ];

  const serviceParamCols: Column<ServiceParamItem>[] = [
    { key: "k", title: P.paramCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
    { key: "map", title: P.paramMapping, width: 150, dataIndex: "mapping" },
    {
      key: "val",
      title: P.paramCols.value,
      render: (_, r) =>
        r.sensitive ? (
          <StatusDot tone={r.hasValue ? "success" : "neutral"}>{r.hasValue ? P.sensitive : P.notSet}</StatusDot>
        ) : r.value ? (
          <Mono>{r.value}</Mono>
        ) : (
          <span className={s.muted}>{P.notSet}</span>
        ),
    },
    { key: "desc", title: P.paramDesc, ellipsis: true, render: (_, r) => r.description || msg.common.empty },
    { key: "upd", title: P.paramCols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: P.paramCols.actions,
      width: 196,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite && r.sensitive && r.hasValue
              ? { key: "rev", label: P.reveal, onClick: () => void revealService.mutateAsync(r.id) }
              : false,
            canWrite ? { key: "ed", label: P.edit, onClick: () => openEditServiceParam(r) } : false,
            canWrite
              ? {
                  key: "del",
                  label: msg.common.delete,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: P.deleteParamTitle(r.key),
                      content: P.deleteParamBody,
                      danger: true,
                      okText: msg.common.delete,
                      onOk: async () => {
                        await delService.mutateAsync(r.id);
                      },
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ];

  const historyCols: Column<ParamHistoryEntry>[] = [
    { key: "at", title: P.historyCols.at, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
    { key: "cat", title: P.historyCols.category, width: 96, render: (_, r) => <Tag>{P.historyCategory[r.category] ?? r.category}</Tag> },
    {
      key: "sc",
      title: P.historyCols.scope,
      width: 140,
      render: (_, r) => r.serviceName || (r.scope === "ALL" ? P.scopeAllEnvs : r.scope === env ? P.scopeCurrentEnv : r.scope || msg.common.empty),
    },
    { key: "k", title: P.historyCols.key, render: (_, r) => <Mono>{r.paramKey}</Mono> },
    { key: "act", title: P.historyCols.action, width: 84, render: (_, r) => <Tag>{P.historyAction[r.action] ?? r.action}</Tag> },
    { key: "old", title: P.historyCols.oldValue, ellipsis: true, render: (_, r) => (r.oldValue ? <Mono>{r.oldValue}</Mono> : msg.common.empty) },
    { key: "new", title: P.historyCols.newValue, ellipsis: true, render: (_, r) => (r.newValue ? <Mono>{r.newValue}</Mono> : msg.common.empty) },
    { key: "actor", title: P.historyCols.actor, width: 120, render: (_, r) => r.actorName || r.actorId || msg.common.empty },
  ];

  const certCols: Column<SiteCertificate>[] = [
    { key: "n", title: P.certCols.name, dataIndex: "name" },
    { key: "svc", title: P.certCols.service, width: 140, render: (_, r) => r.serviceName || msg.common.empty },
    { key: "sub", title: P.certCols.subject, ellipsis: true, render: (_, r) => (r.subject ? <Mono>{r.subject}</Mono> : msg.common.empty) },
    { key: "exp", title: P.certCols.expiresAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.expiresAt} /> },
    { key: "days", title: P.certCols.days, width: 100, align: "right", dataIndex: "daysRemaining" },
    {
      key: "st",
      title: P.certCols.status,
      width: 112,
      render: (_, r) => <StatusDot tone={certStatusTone(r.expiryStatus)}>{P.certStatus[r.expiryStatus] ?? r.expiryStatus}</StatusDot>,
    },
    { key: "upd", title: P.certCols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
  ];

  const cpuUnitOpts = [
    { value: "m", label: P.unitMilli },
    { value: "core", label: P.unitCore },
  ];
  const memUnitOpts = [
    { value: "Mi", label: "Mi" },
    { value: "Gi", label: "Gi" },
  ];

  return (
    <Card fill>
      <CardTabs
        label={P.tabs.plan}
        active={tab}
        items={[
          { key: "plan", label: P.tabs.plan, to: `${base}/plan` },
          { key: "environment", label: P.tabs.environment, to: `${base}/environment` },
          { key: "service", label: P.tabs.service, to: `${base}/service` },
          { key: "spec", label: P.tabs.spec, to: `${base}/spec` },
          { key: "certs", label: P.tabs.certs, to: `${base}/certs`, count: certs.data?.length },
          { key: "history", label: P.tabs.history, to: `${base}/history` },
        ]}
      />

      {tab === "history" ? (
        <>
          <Toolbar
            search={{ value: histQ, onChange: setHistQ, placeholder: P.search }}
            filters={[
              {
                key: "cat",
                label: P.historyCols.category,
                value: histCat || undefined,
                onChange: (v) => setHistCat(v ?? ""),
                options: [
                  { value: "site_plan", label: P.historyCategory.site_plan },
                  { value: "global", label: P.historyCategory.global },
                  { value: "service", label: P.historyCategory.service },
                  { value: "spec", label: P.historyCategory.spec },
                ],
              },
            ]}
            updatedAt={paramHistory.dataUpdatedAt}
            onRefresh={() => void paramHistory.refetch()}
            refreshing={paramHistory.isFetching}
          />
          <DataTable<ParamHistoryEntry>
            columns={historyCols}
            data={paramHistory.data ?? []}
            rowKey={(r) => r.id}
            query={paramHistory}
            empty={{ title: P.historyEmpty, description: P.historyEmptyDesc }}
          />
        </>
      ) : tab === "certs" ? (
        <>
          <Toolbar
            updatedAt={certs.dataUpdatedAt}
            onRefresh={() => void certs.refetch()}
            refreshing={certs.isFetching}
            actions={
              canWrite ? (
                <Button type="primary" icon={<Plus size={15} />} onClick={() => setCertOpen(true)}>
                  {P.addCert}
                </Button>
              ) : undefined
            }
          />
          <DataTable<SiteCertificate> columns={certCols} data={certs.data ?? []} rowKey={(r) => r.id} query={certs} empty={{ title: msg.common.empty }} />
        </>
      ) : !activeVersionId ? (
        <CardBody>
          {versions.isLoading ? (
            <Skeleton active paragraph={{ rows: 6 }} />
          ) : (
            <EmptyState
              title={P.noVersionTitle}
              description={P.noVersionDesc}
              action={
                <Button type="primary" onClick={() => navigate(envHref(env, "delivery/versions"))}>
                  {P.goVersions}
                </Button>
              }
            />
          )}
        </CardBody>
      ) : (
        <>
          <Toolbar
            search={tab === "environment" || tab === "service" ? { value: search, onChange: setSearch, placeholder: P.search } : undefined}
            filters={
              tab === "service"
                ? [
                    {
                      key: "svc",
                      label: P.services,
                      value: svcFilter,
                      onChange: setSvcFilter,
                      options: services.map((sv) => ({ value: sv.name, label: sv.name })),
                    },
                  ]
                : undefined
            }
            updatedAt={plan.dataUpdatedAt}
            onRefresh={() => {
              void plan.refetch();
              if (tab === "environment") void globalParams.refetch();
              if (tab === "service") void serviceParams.refetch();
            }}
            refreshing={plan.isFetching || globalParams.isFetching || serviceParams.isFetching}
            tools={versionPicker}
            actions={
              canWrite && (tab === "environment" || tab === "service") ? (
                <Button
                  type="primary"
                  icon={<Plus size={15} />}
                  onClick={() => openNewCustomParam(tab === "environment" ? "global" : "service")}
                >
                  {P.addParam}
                </Button>
              ) : undefined
            }
          />

          {(plan.data?.validationErrors ?? []).length > 0 && (
            <div className={s.pad}>
              <Notice type="warning">{`${P.validation} (${(plan.data?.validationErrors ?? []).join(msg.common.listSep)})`}</Notice>
            </div>
          )}

          {tab === "plan" && (
            <DataTable
              columns={[
                { key: "svc", title: P.planCols.service, dataIndex: "name" },
                { key: "tier", title: P.planCols.tier, width: 76, render: (_, r) => <Tag>{r.tier}</Tag> },
                { key: "mode", title: P.planCols.mode, width: 108, render: (_, r) => V.mode[r.deployMode] ?? r.deployMode },
                {
                  key: "hosts",
                  title: P.planCols.hosts,
                  render: (_, r) => {
                    const b = bindingBySvc.get(r.name);
                    return (b?.hosts ?? []).length > 0 ? <Mono>{b?.hosts.join(", ")}</Mono> : <span className={s.muted}>{msg.delivery.sitePlan.noBinding}</span>;
                  },
                },
                {
                  key: "grp",
                  title: P.planCols.group,
                  width: 140,
                  render: (_, r) => {
                    const gid = bindingBySvc.get(r.name)?.dynamicGroupId;
                    return gid ? groupNameById.get(gid) ?? gid : msg.common.empty;
                  },
                },
                {
                  key: "rep",
                  title: P.planCols.replicas,
                  width: 88,
                  align: "right",
                  render: (_, r) => String(bindingBySvc.get(r.name)?.replicas ?? r.defaultReplicas),
                },
                {
                  key: "port",
                  title: P.planCols.port,
                  width: 88,
                  align: "right",
                  render: (_, r) => {
                    const pt = bindingBySvc.get(r.name)?.port;
                    return pt ? <Mono>{String(pt)}</Mono> : msg.common.empty;
                  },
                },
                {
                  key: "ops",
                  title: P.paramCols.actions,
                  width: 112,
                  render: (_, r) => (
                    <RowActions actions={[canWrite ? { key: "ed", label: P.editBinding, onClick: () => openBindingEditor(r.name, r.defaultReplicas) } : false]} />
                  ),
                },
              ]}
              data={services}
              rowKey={(r) => r.name}
              query={plan}
              empty={{ title: msg.delivery.scene.noServices }}
            />
          )}

          {(tab === "environment" || tab === "service") && (
            <>
              <DataTable<ParamValueView>
                columns={paramCols}
                data={mergedParams}
                rowKey={(r) => `${r.scope}:${r.service ?? ""}:${r.key}`}
                query={plan}
                empty={{ title: P.empty }}
              />
              {tab === "environment" && filteredGlobalParams.length > 0 && (
                <DataTable<GlobalParamItem>
                  columns={globalCols}
                  data={filteredGlobalParams}
                  rowKey={(r) => r.id}
                  query={globalParams}
                  empty={{ title: msg.common.empty }}
                />
              )}
              {tab === "service" && filteredServiceParams.length > 0 && (
                <DataTable<ServiceParamItem>
                  columns={serviceParamCols}
                  data={filteredServiceParams}
                  rowKey={(r) => r.id}
                  query={serviceParams}
                  empty={{ title: msg.common.empty }}
                />
              )}
            </>
          )}

          {tab === "spec" && (
            <DataTable
              columns={[
                { key: "svc", title: P.specCols.service, dataIndex: "name" },
                {
                  key: "plan",
                  title: P.specCols.planned,
                  render: (_, r) => {
                    const sp = bindingBySvc.get(r.name)?.spec ?? r.defaultSpec ?? {};
                    const entries = Object.entries(sp).filter(([, v]) => !!v);
                    return entries.length > 0 ? <Mono>{entries.map(([k, v]) => `${k}=${v}`).join(" · ")}</Mono> : msg.common.empty;
                  },
                },
                {
                  key: "run",
                  title: P.specCols.running,
                  render: (_, r) => {
                    const run = runningBySvc.get(r.name)?.runningSpec;
                    const entries = Object.entries(run ?? {}).filter(([, v]) => !!v);
                    return entries.length > 0 ? <Mono>{entries.map(([k, v]) => `${k}=${v}`).join(" · ")}</Mono> : <span className={s.muted}>{P.noRunningSpec}</span>;
                  },
                },
                {
                  key: "ops",
                  title: P.paramCols.actions,
                  width: 112,
                  render: (_, r) => <RowActions actions={[canWrite ? { key: "sp", label: P.editSpec, onClick: () => openSpecEditor(r.name) } : false]} />,
                },
              ]}
              data={services}
              rowKey={(r) => r.name}
              query={plan}
              empty={{ title: msg.delivery.scene.noServices }}
            />
          )}
        </>
      )}

      <FormDrawer
        open={editBinding !== null}
        title={editBinding ? P.bindingTitle(editBinding.serviceName) : ""}
        size={720}
        submitting={savePlan.isPending}
        onClose={() => setEditBinding(null)}
        onSubmit={() => void submitBinding()}
      >
        <Form form={bindingForm} layout="vertical">
          <Form.Item name="targetEnvironment" label={P.target}>
            <Input />
          </Form.Item>
          <Form.Item label={P.hosts}>
            <HostPicker env={env} value={bindingHosts} onChange={setBindingHosts} valueKey="hostName" />
          </Form.Item>
          <Form.Item name="dynamicGroupId" label={P.group}>
            <Select allowClear options={(dynamicGroups.data ?? []).map((g) => ({ value: g.id, label: g.name }))} />
          </Form.Item>
          <Form.Item name="replicas" label={P.replicas}>
            <InputNumber min={1} max={256} />
          </Form.Item>
          <Form.Item name="port" label={P.port}>
            <InputNumber min={0} max={65535} />
          </Form.Item>
          <Form.Item name="workPath" label={P.workPath}>
            <Input />
          </Form.Item>
        </Form>
      </FormDrawer>

      <FormDrawer
        open={editParam !== null}
        title={editParam ? P.editTitle(editParam.key) : ""}
        size={480}
        submitting={savePlan.isPending}
        onClose={() => setEditParam(null)}
        onSubmit={async () => {
          if (!editParam) return;
          const v = await paramForm.validateFields();
          await savePlan.mutateAsync({
            product,
            versionId: activeVersionId,
            parameters: [{ key: editParam.key, scope: editParam.scope, service: editParam.service, value: v.value ?? "", sensitive: editParam.sensitive }],
          });
        }}
      >
        <Form form={paramForm} layout="vertical">
          <Form.Item name="value" label={P.value} extra={editParam?.sensitive ? P.sensitiveHelp : undefined}>
            {editParam?.sensitive ? <Input.Password /> : <Input />}
          </Form.Item>
        </Form>
      </FormDrawer>

      <FormDrawer
        open={editSpec !== null}
        title={editSpec ? `${P.spec} · ${editSpec.serviceName}` : ""}
        size={480}
        submitting={savePlan.isPending}
        onClose={() => setEditSpec(null)}
        onSubmit={() => void submitSpec()}
      >
        <Form form={specForm} layout="vertical">
          <VStack gap={12}>
            <Form.Item label={P.specCpuApply}>
              <HStack>
                <Form.Item name="cpuApplyAmt" noStyle><InputNumber min={0} /></Form.Item>
                <Form.Item name="cpuApplyUnit" noStyle><Select className={s.selectUnit} options={cpuUnitOpts} /></Form.Item>
              </HStack>
            </Form.Item>
            <Form.Item label={P.specCpuLimit}>
              <HStack>
                <Form.Item name="cpuLimitAmt" noStyle><InputNumber min={0} /></Form.Item>
                <Form.Item name="cpuLimitUnit" noStyle><Select className={s.selectUnit} options={cpuUnitOpts} /></Form.Item>
              </HStack>
            </Form.Item>
            <Form.Item label={P.specMemApply}>
              <HStack>
                <Form.Item name="memApplyAmt" noStyle><InputNumber min={0} /></Form.Item>
                <Form.Item name="memApplyUnit" noStyle><Select className={s.selectMemUnit} options={memUnitOpts} /></Form.Item>
              </HStack>
            </Form.Item>
            <Form.Item label={P.specMemLimit}>
              <HStack>
                <Form.Item name="memLimitAmt" noStyle><InputNumber min={0} /></Form.Item>
                <Form.Item name="memLimitUnit" noStyle><Select className={s.selectMemUnit} options={memUnitOpts} /></Form.Item>
              </HStack>
            </Form.Item>
          </VStack>
        </Form>
      </FormDrawer>

      <FormDrawer
        open={editCustom !== null}
        title={
          editCustom
            ? editCustom.id
              ? editCustom.kind === "global"
                ? P.editGlobalTitle(editCustom.key ?? "")
                : P.editServiceTitle(editCustom.key ?? "")
              : editCustom.kind === "global"
                ? P.addGlobalTitle
                : P.addServiceTitle
            : ""
        }
        size={480}
        submitting={saveCustomGlobal.isPending || saveCustomService.isPending}
        onClose={() => setEditCustom(null)}
        onSubmit={async () => {
          if (!editCustom) return;
          const v = await customForm.validateFields();
          if (editCustom.kind === "global") {
            await saveCustomGlobal.mutateAsync({
              id: editCustom.id,
              appid: v.appid || env,
              key: v.key.trim(),
              value: v.value ?? "",
              description: (v.description ?? "").trim(),
              sensitive: !!v.sensitive,
            });
          } else {
            await saveCustomService.mutateAsync({
              id: editCustom.id,
              appid: v.appid || env,
              mapping: (v.mapping ?? "").trim(),
              key: v.key.trim(),
              value: v.value ?? "",
              description: (v.description ?? "").trim(),
              sensitive: !!v.sensitive,
            });
          }
        }}
      >
        <Form form={customForm} layout="vertical">
          <Form.Item name="appid" label={P.paramScopeApp} rules={[{ required: true }]}>
            <Select
              options={[
                { value: env, label: P.scopeCurrentEnv },
                { value: "ALL", label: P.scopeAllEnvs },
              ]}
            />
          </Form.Item>
          {editCustom?.kind === "service" && (
            <Form.Item name="mapping" label={P.paramMapping} rules={[{ required: true }]}>
              <Input />
            </Form.Item>
          )}
          <Form.Item name="key" label={P.paramKey} rules={[{ required: true }]}>
            <Input disabled={!!editCustom?.id} />
          </Form.Item>
          <Form.Item name="sensitive" label={P.paramSensitive} valuePropName="checked">
            <Switch />
          </Form.Item>
          <Form.Item name="value" label={P.value} extra={editCustom?.sensitive ? P.sensitiveHelp : undefined}>
            {editCustom?.sensitive ? <Input.Password /> : <Input />}
          </Form.Item>
          <Form.Item name="description" label={P.paramDesc}>
            <Input />
          </Form.Item>
        </Form>
      </FormDrawer>

      <FormDrawer
        open={certOpen}
        title={P.addCert}
        size={480}
        submitting={saveCert.isPending}
        onClose={() => setCertOpen(false)}
        onSubmit={async () => {
          const v = await certForm.validateFields();
          await saveCert.mutateAsync({
            name: v.name,
            serviceName: v.serviceName,
            subject: v.subject,
            expiresAt: v.expiresAt ? v.expiresAt.format("YYYY-MM-DDTHH:mm:ssZ") : "",
          });
        }}
      >
        <Form form={certForm} layout="vertical">
          <Form.Item name="name" label={P.certName} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="serviceName" label={P.certService}>
            <Input />
          </Form.Item>
          <Form.Item name="subject" label={P.certSubject}>
            <Input />
          </Form.Item>
          <Form.Item name="expiresAt" label={P.certExpires} rules={[{ required: true }]}>
            <DatePicker showTime format="YYYY-MM-DD HH:mm:ss" placeholder={P.certExpiresPick} />
          </Form.Item>
        </Form>
      </FormDrawer>
    </Card>
  );
}
