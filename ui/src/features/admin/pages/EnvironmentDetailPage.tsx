// 环境详情（DESIGN.md 7.7，P3）：左栏对象面板 + 四组分区导航，右栏按选中分区渲染。
import { useState } from "react";
import { useParams } from "react-router";
import { Button, Skeleton } from "antd";
import { msg } from "@/i18n";
import { PageCard, Pane, SplitCard } from "@/components/Card/Card";
import { NotFound } from "@/components/Guard/Guard";
import { Descriptions, ObjectPanel, SectionNav } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { ErrorState } from "@/components/States/States";
import { StatusTag } from "@/components/Status/Status";
import { usePermissions } from "@/lib/auth";
import { ENV_CLASS_TONE, normalizeEnvClass } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { enc } from "@/lib/request/client";
import { useEnvIntegration, useSystemEnvironment, type SystemEnvironment } from "../api";
import { EnvApiCallSection, EnvDeliveryFilesSection, EnvK8sSection, clusterStatus } from "../sections/EnvApiK8sFilesSection";
import { EnvEditDrawer } from "../sections/EnvEditDrawer";
import { EnvMembersSection } from "../sections/EnvMembersSection";
import { EnvRegistrySection, EnvStorageSection } from "../sections/EnvRegistryStorageSection";
import { EnvAppsSection, EnvTargetsSection } from "../sections/EnvTargetsAppsSection";
import { normalizeEnvRole } from "../util";
import s from "../admin.module.css";

const E = msg.admin.env;
const C = msg.admin.common;

const SECTIONS = [
  "basic",
  "members",
  "targets",
  "apps",
  "registry",
  "storage",
  "apicall",
  "k8s",
  "files",
] as const;

type EnvSection = (typeof SECTIONS)[number];

export function EnvironmentDetailPage() {
  const { id = "", section = "basic" } = useParams();
  const envQuery = useSystemEnvironment(id);
  const env = envQuery.data;
  const cluster = useEnvIntegration(env && !envQuery.error ? env.id : "", "k8s_cluster");
  const known = SECTIONS.includes(section as EnvSection);
  const sec = section as EnvSection;

  usePageCrumbs([
    env && { label: env.name, to: `/console/admin/environments/${enc(env.id)}/basic` },
    known && { label: E.sections[sec] },
  ]);

  if (!known) return <NotFound />;
  if (envQuery.isLoading) return <PageCard><div className={s.section}><Skeleton active /></div></PageCard>;
  if (envQuery.error || !env) return <PageCard><ErrorState error={envQuery.error} onRetry={() => void envQuery.refetch()} /></PageCard>;

  const cls = normalizeEnvClass(env.class);
  const base = `/console/admin/environments/${enc(env.id)}`;

  return (
    <SplitCard>
      <Pane width="side">
        <ObjectPanel
          name={env.name}
          meta={
            <StatusTag tone={ENV_CLASS_TONE[cls]} icon={false}>
              {E.classes[cls] ?? env.class}
            </StatusTag>
          }
          facts={[
            { label: E.facts.myRole, value: env.role ? C.levels[normalizeEnvRole(env.role)] : msg.common.empty },
            { label: E.facts.paramMode, value: env.localDeploymentParameters ? E.paramLocal : E.paramTemplate },
          ]}
        />
        <SectionNav
          label={E.navLabel}
          active={sec}
          groups={[
            { items: [{ key: "basic", label: E.sections.basic, to: `${base}/basic` }] },
            { title: E.groups.member, items: [{ key: "members", label: E.sections.members, to: `${base}/members` }] },
            {
              title: E.groups.release,
              items: [
                { key: "targets", label: E.sections.targets, to: `${base}/targets` },
                { key: "apps", label: E.sections.apps, to: `${base}/apps` },
              ],
            },
            {
              title: E.groups.resource,
              items: [
                { key: "registry", label: E.sections.registry, to: `${base}/registry` },
                { key: "storage", label: E.sections.storage, to: `${base}/storage` },
                { key: "apicall", label: E.sections.apicall, to: `${base}/apicall` },
                { key: "k8s", label: E.sections.k8s, to: `${base}/k8s`, status: clusterStatus(env.id, cluster) },
                { key: "files", label: E.sections.files, to: `${base}/files` },
              ],
            },
          ]}
        />
      </Pane>
      <Pane>
        {sec === "basic" && <EnvBasicSection env={env} />}
        {sec === "members" && <EnvMembersSection envId={env.id} />}
        {sec === "targets" && <EnvTargetsSection envId={env.id} />}
        {sec === "apps" && <EnvAppsSection envId={env.id} />}
        {sec === "registry" && <EnvRegistrySection envId={env.id} />}
        {sec === "storage" && <EnvStorageSection envId={env.id} />}
        {sec === "apicall" && <EnvApiCallSection envId={env.id} />}
        {sec === "k8s" && <EnvK8sSection key={env.id} envId={env.id} query={cluster} />}
        {sec === "files" && <EnvDeliveryFilesSection envId={env.id} />}
      </Pane>
    </SplitCard>
  );
}

function EnvBasicSection({ env }: { env: SystemEnvironment }) {
  const perms = usePermissions(undefined);
  const canWrite = perms.has("system.environment:write");
  const [editing, setEditing] = useState(false);
  const cls = normalizeEnvClass(env.class);

  return (
    <div className={s.section}>
      <div className={s.sectionHead}>
        <h3 className={s.sectionTitle}>{E.basic.title}</h3>
        {canWrite && (
          <Button type="primary" onClick={() => setEditing(true)}>
            {C.edit}
          </Button>
        )}
      </div>
      {cls === "production" && <Notice type="warning">{E.basic.prodHint}</Notice>}
      <Descriptions
        columns={2}
        items={[
          { label: E.basic.name, value: env.name },
          {
            label: E.basic.class,
            value: (
              <StatusTag tone={ENV_CLASS_TONE[cls]} icon={false}>
                {E.classes[cls] ?? env.class}
              </StatusTag>
            ),
          },
          { label: E.basic.paramMode, value: env.localDeploymentParameters ? E.paramLocal : E.paramTemplate },
          { label: E.basic.defaultTarget, value: env.defaultTarget },
          { label: E.basic.description, value: env.description, span: 2 },
        ]}
      />
      <EnvEditDrawer open={editing} editing={env} onClose={() => setEditing(false)} />
    </div>
  );
}
