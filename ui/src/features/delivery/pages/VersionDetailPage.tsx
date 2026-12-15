// 产品版本详情（DESIGN.md 7.10，P3）：左栏只读版本摘要，右栏按页签查看服务与依赖、参数定义、脚本登记、制品与版本差异。
import { useState } from "react";
import { useParams } from "react-router";
import { Select, Skeleton } from "antd";
import { msg } from "@/i18n";
import { CardBody, Pane, SplitCard } from "@/components/Card/Card";
import { DataTable, type Column } from "@/components/DataTable/DataTable";
import { Bytes, CopyText, Mono, Person, Time } from "@/components/Display/Display";
import { ObjectPanel } from "@/components/Info/Info";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { EmptyState, ErrorState, ForbiddenState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { CardTabs } from "@/components/Tabs/Tabs";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { enc } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import {
  useEnvVersions,
  useProductVersion,
  useVersionDiff,
  type ArtifactEntry,
  type ParamDefinition,
  type ServiceSpec,
  type VersionFile,
} from "../api";
import { VersionScriptDiff } from "../sections/VersionScriptDiff";
import L from "../versionScriptDiff.json";
import { VersionScripts } from "../sections/VersionScripts";
import { diffActionTone } from "../util";
import s from "../delivery.module.css";

const D = msg.delivery;
const V = D.versions;

export function VersionDetailPage() {
  const env = useRequiredEnvId();
  const { id, tab = "services" } = useParams<{ id: string; tab?: string }>();
  const [selectedId, setCompareId] = useState<string | undefined>(undefined);

  const ver = useProductVersion(id);
  const allVersions = useEnvVersions(env);
  const compareId = !allVersions.error && selectedId !== id && allVersions.data?.some(v => v.id === selectedId) ? selectedId : undefined;
  const diff = useVersionDiff(compareId, id);

  if (ver.isLoading) {
    return (
      <SplitCard>
        <Pane width="side"><div className={s.pad}><Skeleton active /></div></Pane>
        <Pane><div className={s.pad}><Skeleton active paragraph={{ rows: 8 }} /></div></Pane>
      </SplitCard>
    );
  }
  if (ver.error || !ver.data) {
    return <ErrorState error={ver.error} onRetry={() => void ver.refetch()} />;
  }

  const pv = ver.data;
  const base = envHref(env, `delivery/versions/${enc(pv.id)}`);

  const serviceCols: Column<ServiceSpec>[] = [
    { key: "name", title: V.serviceCols.name, dataIndex: "name" },
    { key: "tier", title: V.serviceCols.tier, width: 76, render: (_, r) => <Tag>{r.tier}</Tag> },
    { key: "deps", title: V.serviceCols.depends, render: (_, r) => ((r.dependsOn ?? []).length ? r.dependsOn?.join(", ") : msg.common.empty) },
    { key: "mode", title: V.serviceCols.mode, width: 112, render: (_, r) => V.mode[r.deployMode] ?? r.deployMode },
    { key: "tpl", title: V.serviceCols.template, render: (_, r) => (r.templateRef ? <Mono>{r.templateRef}</Mono> : msg.common.empty) },
    { key: "rep", title: V.serviceCols.replicas, width: 100, align: "right", dataIndex: "defaultReplicas" },
    { key: "chk", title: V.serviceCols.checks, width: 88, align: "right", render: (_, r) => String((r.checks ?? []).length) },
    { key: "art", title: V.serviceCols.artifacts, width: 88, align: "right", render: (_, r) => String((r.artifactRefs ?? []).length) },
  ];

  const paramCols: Column<ParamDefinition>[] = [
    { key: "key", title: V.paramCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
    { key: "scope", title: V.paramCols.scope, width: 112, render: (_, r) => V.paramScope[r.scope] ?? r.scope },
    { key: "svc", title: V.paramCols.service, width: 140, render: (_, r) => r.service || msg.common.empty },
    { key: "type", title: V.paramCols.type, width: 96, render: (_, r) => <Tag>{r.type}</Tag> },
    { key: "req", title: V.paramCols.required, width: 72, render: (_, r) => (r.required ? msg.common.yes : msg.common.no) },
    { key: "def", title: V.paramCols.default, render: (_, r) => (r.defaultValue ? <Mono>{r.defaultValue}</Mono> : msg.common.empty) },
    { key: "desc", title: V.paramCols.description, dataIndex: "description", ellipsis: true },
  ];

  const artifactCols: Column<ArtifactEntry>[] = [
    { key: "name", title: V.artifactCols.name, dataIndex: "name" },
    { key: "svc", title: V.artifactCols.service, dataIndex: "service_name" },
    { key: "type", title: V.artifactCols.type, width: 96, render: (_, r) => <Tag>{r.type}</Tag> },
    { key: "ver", title: V.artifactCols.version, width: 112, render: (_, r) => <Mono>{r.version}</Mono> },
    { key: "sha", title: V.artifactCols.digest, width: 168, render: (_, r) => <CopyText value={r.checksum_sha256} /> },
    { key: "sz", title: V.artifactCols.size, width: 108, align: "right", render: (_, r) => <Bytes value={r.size} /> },
    { key: "tr", title: V.artifactCols.transferred, width: 88, render: (_, r) => (r.transferred ? msg.common.yes : msg.common.no) },
  ];

  const fileCols: Column<VersionFile>[] = [
    { key: "svc", title: V.fileCols.service, dataIndex: "serviceName", width: 160 },
    { key: "kind", title: V.fileCols.kind, width: 120, render: (_, r) => <Tag>{V.fileKind[r.kind] ?? r.kind}</Tag> },
    { key: "path", title: V.fileCols.path, render: (_, r) => <Mono>{r.relPath}</Mono> },
    { key: "sha", title: V.fileCols.digest, width: 180, render: (_, r) => <CopyText value={r.sha256} /> },
    { key: "sz", title: V.fileCols.size, width: 108, align: "right", render: (_, r) => <Bytes value={r.sizeBytes} /> },
  ];

  const otherVersions = (allVersions.data ?? []).filter((x) => x.id !== pv.id);

  return (
    <SplitCard>
      <Pane width="side">
        <ObjectPanel
          name={<Mono>{pv.version}</Mono>}
          meta={
            <HStack gap={4}>
              <Tag>{pv.product}</Tag>
              <StatusDot tone={pv.signedVerified ? "success" : "neutral"}>{pv.signedVerified ? V.signed : V.unsigned}</StatusDot>
            </HStack>
          }
          facts={[
            { label: V.facts.product, value: pv.product },
            { label: V.facts.digest, value: <CopyText value={pv.manifestSha256} /> },
            { label: V.facts.upgradeFrom, value: (pv.upgradeFrom ?? []).join(", ") || msg.common.empty },
            { label: V.facts.creator, value: <Person name={pv.createdBy} /> },
            { label: V.facts.createdAt, value: <Time value={pv.createdAt} /> },
          ]}
        />
        <div className={s.sidePad}>
          <Notice type="info">{V.immutable}</Notice>
        </div>
      </Pane>

      <Pane>
        <CardTabs
          label={V.tabs.services}
          active={tab}
          items={[
            { key: "services", label: V.tabs.services, to: `${base}/services`, count: pv.services?.length },
            { key: "params", label: V.tabs.params, to: `${base}/params`, count: pv.parameters?.length },
            { key: "scripts", label: V.tabs.scripts, to: `${base}/scripts`, count: pv.scripts?.length },
            { key: "artifacts", label: V.tabs.artifacts, to: `${base}/artifacts`, count: pv.artifacts?.length },
            { key: "diff", label: V.tabs.diff, to: `${base}/diff` },
          ]}
        />
        <CardBody scroll>
          {tab === "services" && (
            <DataTable<ServiceSpec> columns={serviceCols} data={pv.services ?? []} rowKey={(r) => r.name} query={ver} empty={{ title: D.scene.noServices }} />
          )}
          {tab === "params" && (
            <DataTable<ParamDefinition> columns={paramCols} data={pv.parameters ?? []} rowKey={(r) => `${r.scope}:${r.service ?? ""}:${r.key}`} query={ver} empty={{ title: D.params.empty }} />
          )}
          {tab === "scripts" && <VersionScripts env={env} versionId={pv.id} manifest={pv.scripts ?? []} />}
          {tab === "artifacts" && (
            <VStack gap={16}>
              <DataTable<ArtifactEntry> columns={artifactCols} data={pv.artifacts ?? []} rowKey={(r) => r.id || `${r.service_name}:${r.name}`} query={ver} empty={{ title: msg.common.empty }} />
              <SectionTitle>{V.filesTitle}</SectionTitle>
              <DataTable<VersionFile> columns={fileCols} data={pv.files ?? []} rowKey={(r) => r.id || `${r.serviceName}:${r.kind}`} query={ver} empty={{ title: V.filesEmpty }} />
            </VStack>
          )}
          {tab === "diff" && (
            <VStack gap={16}>
              <HStack>
                <span className={s.strong}>{V.diffWith}</span>
                <Select
                  className={s.selectWide}
                  aria-label={V.diffWith}
                  placeholder={V.diffPick}
                  value={compareId}
                  onChange={setCompareId}
                  options={otherVersions.map((x) => ({ value: x.id, label: `${x.product} · ${x.version}` }))}
                />
                {compareId && <span className={s.muted}>{L.direction}</span>}
              </HStack>
              {allVersions.isLoading ? (
                <Skeleton active />
              ) : allVersions.error ? (
                <ErrorState error={allVersions.error} onRetry={() => void allVersions.refetch()} />
              ) : !otherVersions.length ? (
                <EmptyState title={L.noSource} />
              ) : !compareId ? (
                <EmptyState title={V.diffPick} description={V.diffHint} />
              ) : diff.isLoading ? (
                <Skeleton active />
              ) : isApiError(diff.error) && diff.error.status === 403 ? (
                <ForbiddenState />
              ) : diff.error || !diff.data ? (
                <ErrorState title={L.failed} error={isApiError(diff.error) && diff.error.status === 500 ? diff.error : new Error(L.invalid)}
                  onRetry={() => void diff.refetch()} />
              ) : diff.data.fromVersionId !== compareId || diff.data.toVersionId !== id ? (
                <ErrorState title={L.failed} error={new Error(L.mismatch)} onRetry={() => void diff.refetch()} />
              ) : (
                <VStack gap={16}>
                  <SectionTitle>{V.diffSections.services}</SectionTitle>
                  <DataTable
                    columns={[
                      { key: "k", title: V.diffCols.key, dataIndex: "serviceName" },
                      {
                        key: "a",
                        title: V.diffCols.action,
                        width: 110,
                        render: (_, r) => <StatusDot tone={diffActionTone(r.action)}>{V.diffAction[r.action] ?? r.action}</StatusDot>,
                      },
                      {
                        key: "c",
                        title: V.diffCols.category,
                        width: 160,
                        render: (_, r) => (r.categories ?? []).join(msg.common.listSep) || msg.common.empty,
                      },
                      { key: "d", title: V.diffCols.detail, render: (_, r) => (r.reasons ?? []).join(msg.common.listSep) || msg.common.empty },
                    ]}
                    data={(diff.data.services ?? []).filter((x) => x.action !== "unchanged")}
                    rowKey={(r) => r.serviceName}
                    query={diff}
                    empty={{ title: L.sameServices }}
                  />
                  <SectionTitle>{V.diffSections.artifacts}</SectionTitle>
                  <DataTable
                    columns={[
                      { key: "k", title: V.diffCols.key, dataIndex: "key" },
                      { key: "s", title: V.diffCols.service, dataIndex: "service" },
                      {
                        key: "a",
                        title: V.diffCols.action,
                        width: 110,
                        render: (_, r) => <StatusDot tone={diffActionTone(r.action)}>{V.diffAction[r.action] ?? r.action}</StatusDot>,
                      },
                      { key: "d", title: V.diffCols.detail, dataIndex: "detail" },
                    ]}
                    data={(diff.data.artifacts ?? []).filter((x) => x.action !== "unchanged")}
                    rowKey={(r) => `${r.service ?? ""}:${r.key}`}
                    query={diff}
                    empty={{ title: L.sameArtifacts }}
                  />
                  <SectionTitle>{V.diffSections.scripts}</SectionTitle>
                  <VersionScriptDiff scripts={diff.data.scripts} />
                  <SectionTitle>{V.diffSections.parameters}</SectionTitle>
                  <DataTable
                    columns={[
                      { key: "k", title: V.diffCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
                      { key: "s", title: V.diffCols.service, dataIndex: "service" },
                      {
                        key: "a",
                        title: V.diffCols.action,
                        width: 110,
                        render: (_, r) => <StatusDot tone={diffActionTone(r.action)}>{V.diffAction[r.action] ?? r.action}</StatusDot>,
                      },
                      { key: "d", title: V.diffCols.detail, dataIndex: "detail" },
                    ]}
                    data={(diff.data.parameters ?? []).filter((x) => x.action !== "unchanged")}
                    rowKey={(r) => `${r.service ?? ""}:${r.key}`}
                    query={diff}
                    empty={{ title: L.sameParams }}
                  />
                </VStack>
              )}
            </VStack>
          )}
        </CardBody>
      </Pane>
    </SplitCard>
  );
}
