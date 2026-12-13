// 交付工程与交付台账（DESIGN.md 7.3，P1）：同一卡片页签切换工程列表和已验收台账。
import { useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { Button, Input, Segmented } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { CopyText, Mono, Person, Time } from "@/components/Display/Display";
import { FormModal } from "@/components/Overlay/Forms";
import { StageBar } from "@/components/Progress/Progress";
import { StatusDot, Tag } from "@/components/Status/Status";
import { CardTabs } from "@/components/Tabs/Tabs";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  acceptanceReportUrl,
  deliveryKeys,
  executeProjectAction,
  useEnvLedger,
  usePlatformLedger,
  useProjects,
  type DeliveryProject,
  type LedgerEntry,
} from "../api";
import { projectStageProgress, projectStatusTone } from "../util";
import s from "../delivery.module.css";

const D = msg.delivery;
const L = D.list;
const G = D.ledger;

export function ProjectsPage({ tab = "projects" }: { tab?: "projects" | "ledger" }) {
  const env = useRequiredEnvId();
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const canWrite = perms.has("delivery.project:write");
  const canExec = perms.has("delivery.project:execute");
  const list = useListState({ filterKeys: ["scenario", "status"] });

  const [ledgerScope, setLedgerScope] = useState<"env" | "all">("env");
  const [abandonTarget, setAbandonTarget] = useState<DeliveryProject | null>(null);
  const [abandonReason, setAbandonReason] = useState("");

  const projects = useProjects(env);
  const envLedger = useEnvLedger(env, tab === "ledger" && ledgerScope === "env");
  const allLedger = usePlatformLedger(tab === "ledger" && ledgerScope === "all");

  const abandon = useAction(
    ({ id, reason }: { id: string; reason: string }) => executeProjectAction(env, id, "abandon", { reason }),
    {
      invalidate: [deliveryKeys.projects(env)],
      success: L.abandoned,
      onSuccess: () => {
        setAbandonTarget(null);
        setAbandonReason("");
      },
    },
  );

  const filteredProjects = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (projects.data ?? []).filter((p) => {
      if (list.filters.scenario && p.scenario !== list.filters.scenario) return false;
      if (list.filters.status && p.status !== list.filters.status) return false;
      if (!kw) return true;
      return (
        p.name.toLowerCase().includes(kw) ||
        p.product.toLowerCase().includes(kw) ||
        (p.targetVersion ?? "").toLowerCase().includes(kw)
      );
    });
  }, [projects.data, list.q, list.filters]);

  const ledgerQuery = ledgerScope === "all" ? allLedger : envLedger;
  const filteredLedger = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (ledgerQuery.data ?? []).filter((e) => {
      if (list.filters.scenario && e.scenario !== list.filters.scenario) return false;
      if (!kw) return true;
      return (
        e.product.toLowerCase().includes(kw) ||
        e.version.toLowerCase().includes(kw) ||
        e.projectName.toLowerCase().includes(kw)
      );
    });
  }, [ledgerQuery.data, list.q, list.filters.scenario]);

  const scenarioOptions = Object.entries(D.scenario).map(([value, label]) => ({ value, label }));
  const statusOptions = Object.entries(D.status).map(([value, label]) => ({ value, label }));

  const projectCols: Column<DeliveryProject>[] = [
    {
      key: "name",
      title: L.cols.name,
      render: (_, r) => (
        <div>
          <NameLink to={envHref(env, `delivery/projects/${enc(r.id)}`)}>{r.name}</NameLink>
          <div className={s.muted}>{r.product}</div>
        </div>
      ),
    },
    {
      key: "scenario",
      title: L.cols.scenario,
      width: 112,
      render: (_, r) => <Tag>{D.scenario[r.scenario] ?? r.scenarioLabel ?? r.scenario}</Tag>,
    },
    {
      key: "ver",
      title: L.cols.version,
      width: 128,
      render: (_, r) => (r.targetVersion ? <Mono>{r.targetVersion}</Mono> : msg.common.empty),
    },
    {
      key: "stage",
      title: L.cols.stage,
      width: 210,
      render: (_, r) => {
        const prog = projectStageProgress(r.stageCount, r.status, r.currentStep, r.stepTree);
        const stepLabel = r.status === "accepted" ? L.stageDone : D.status[r.status] ?? r.currentStep;
        return <StageBar total={prog.total} done={prog.done} failed={prog.failed} allOk={prog.allOk} label={stepLabel} />;
      },
    },
    {
      key: "status",
      title: L.cols.status,
      width: 112,
      render: (_, r) => <StatusDot tone={projectStatusTone(r.status)}>{D.status[r.status] ?? r.status}</StatusDot>,
    },
    { key: "creator", title: L.cols.creator, width: 120, render: (_, r) => <Person name={r.createdBy} /> },
    { key: "at", title: L.cols.createdAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
    {
      key: "ops",
      title: L.cols.actions,
      width: 180,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "view", label: L.view, onClick: () => navigate(envHref(env, `delivery/projects/${enc(r.id)}`)) },
            r.acceptanceReportId
              ? {
                  key: "rpt",
                  label: L.exportReport,
                  onClick: () => window.open(acceptanceReportUrl(env, r.id, "pdf"), "_blank", "noopener,noreferrer"),
                }
              : false,
            canExec && !r.readOnly && r.status !== "accepted" && r.status !== "abandoned"
              ? { key: "abandon", label: L.abandon, danger: true, onClick: () => setAbandonTarget(r) }
              : false,
          ]}
        />
      ),
    },
  ];

  const ledgerCols: Column<LedgerEntry>[] = [
    { key: "product", title: G.cols.product, dataIndex: "product", ellipsis: true },
    { key: "ver", title: G.cols.version, width: 124, render: (_, r) => <Mono>{r.version}</Mono> },
    { key: "sc", title: G.cols.scenario, width: 108, render: (_, r) => <Tag>{D.scenario[r.scenario] ?? r.scenario}</Tag> },
    {
      key: "proj",
      title: G.cols.project,
      render: (_, r) =>
        r.envId === env ? (
          <NameLink to={envHref(env, `delivery/projects/${enc(r.projectId)}`)}>{r.projectName}</NameLink>
        ) : (
          r.projectName
        ),
    },
    ...(ledgerScope === "all" ? [{ key: "env", title: G.cols.env, width: 120, render: (_: unknown, r: LedgerEntry) => <Mono>{r.envId}</Mono> }] : []),
    { key: "by", title: G.cols.acceptedBy, width: 112, render: (_, r) => <Person name={r.acceptedBy} /> },
    { key: "at", title: G.cols.acceptedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.acceptedAt} /> },
    { key: "dig", title: G.cols.report, width: 164, render: (_, r) => <CopyText value={r.reportDigest} /> },
    {
      key: "sig",
      title: G.cols.signed,
      width: 140,
      render: (_, r) => (r.signedBy ? <StatusDot tone="success">{G.signedBy(r.signedBy)}</StatusDot> : <span className={s.muted}>{G.notSigned}</span>),
    },
  ];

  return (
    <Card fill>
      <CardTabs
        label={D.tabs.projects}
        active={tab}
        items={[
          { key: "projects", label: D.tabs.projects, to: envHref(env, "delivery/projects"), count: projects.data?.length },
          { key: "ledger", label: D.tabs.ledger, to: envHref(env, "delivery/ledger") },
        ]}
      />
      {tab === "projects" ? (
        <>
          <Toolbar
            search={{ value: list.q, onChange: list.setQ, placeholder: L.search }}
            filters={[
              { key: "scenario", label: L.scenario, value: list.filters.scenario, onChange: (v) => list.setFilter("scenario", v), options: scenarioOptions },
              { key: "status", label: L.status, value: list.filters.status, onChange: (v) => list.setFilter("status", v), options: statusOptions },
            ]}
            filtered={list.filtered}
            onReset={list.reset}
            updatedAt={projects.dataUpdatedAt}
            onRefresh={() => void projects.refetch()}
            refreshing={projects.isFetching}
            actions={
              canWrite ? (
                <Button type="primary" icon={<Plus size={15} />} onClick={() => navigate(envHref(env, "delivery/projects/new"))}>
                  {L.newProject}
                </Button>
              ) : undefined
            }
          />
          <DataTable<DeliveryProject>
            columns={projectCols}
            data={filteredProjects}
            rowKey={(r) => r.id}
            query={projects}
            empty={list.filtered ? { title: L.noMatch } : { title: L.empty, description: L.emptyDesc }}
          />
        </>
      ) : (
        <>
          <Toolbar
            search={{ value: list.q, onChange: list.setQ, placeholder: G.search }}
            filters={[
              { key: "scenario", label: L.scenario, value: list.filters.scenario, onChange: (v) => list.setFilter("scenario", v), options: scenarioOptions },
            ]}
            filtered={list.filtered}
            onReset={list.reset}
            updatedAt={ledgerQuery.dataUpdatedAt}
            onRefresh={() => void ledgerQuery.refetch()}
            refreshing={ledgerQuery.isFetching}
            tools={
              <Segmented
                size="small"
                value={ledgerScope}
                onChange={(v) => setLedgerScope(v as "env" | "all")}
                options={[
                  { value: "env", label: G.scopeEnv },
                  { value: "all", label: G.scopeAll },
                ]}
              />
            }
          />
          <DataTable<LedgerEntry>
            columns={ledgerCols}
            data={filteredLedger}
            rowKey={(r) => r.id}
            query={ledgerQuery}
            empty={{ title: G.empty, description: G.emptyDesc }}
          />
        </>
      )}

      <FormModal
        open={abandonTarget !== null}
        title={abandonTarget ? L.abandonTitle(abandonTarget.name) : ""}
        submitText={L.abandon}
        submitting={abandon.isPending}
        onClose={() => {
          setAbandonTarget(null);
          setAbandonReason("");
        }}
        onSubmit={() => {
          if (!abandonTarget) return;
          abandon.mutate({ id: abandonTarget.id, reason: abandonReason.trim() });
        }}
      >
        <div className={s.listBox}>
          <p>{L.abandonBody}</p>
          <Input.TextArea
            rows={3}
            value={abandonReason}
            onChange={(e) => setAbandonReason(e.target.value)}
            placeholder={L.abandonReason}
          />
        </div>
      </FormModal>
    </Card>
  );
}
