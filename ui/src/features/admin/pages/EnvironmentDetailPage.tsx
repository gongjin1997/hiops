// 环境详情（DESIGN.md 7.7，P3）：左栏对象面板 + 四组分区导航，右栏按选中分区渲染。
import { useState, type ReactNode } from "react";
import { useParams } from "react-router";
import { Button, Collapse, Skeleton } from "antd";
import { msg } from "@/i18n";
import { CardHead, PageCard, Pane, SplitCard } from "@/components/Card/Card";
import { NotFound } from "@/components/Guard/Guard";
import { Descriptions, ObjectPanel, SectionNav } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { ErrorState, ForbiddenState } from "@/components/States/States";
import { StatusTag } from "@/components/Status/Status";
import { useMe, useNavigation, usePermissions } from "@/lib/auth";
import { ENV_CLASS_TONE, normalizeEnvClass, useEnvironments } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { enc } from "@/lib/request/client";
import { useEnvIntegration, useSystemEnvironment, type SystemEnvironment } from "../api";
import { EnvApiCallSection, EnvDeliveryFilesSection, EnvK8sSection, clusterStatus } from "../sections/EnvApiK8sFilesSection";
import { useFilesAccess, type FilesAccess } from "../deliveryFiles/access";
import Files from "../deliveryFiles/messages.json";
import { useClusterAccess, useClusterQuery, type ClusterAccess } from "../cluster/access";
import { cluster as KC } from "../integrationMessages.json";
import { EnvDatabaseSection, type DatabaseAccess } from "../sections/EnvDatabaseSection";
import D from "../databaseMessages.json";
import { CollectionDirectories } from "../fileStores/CollectionDirectories";
import directoryStyles from "../fileStores/directories.module.css";
import { CollectionStorage, type StorageAccess } from "../fileStores/CollectionStorage";
import L from "../fileStores/messages.json";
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

export function EnvironmentFilesPage() {
  const { id = "" } = useParams();
  const { access, loading, failure } = useFilesAccess(id);
  if (loading) return <PageCard><Skeleton active /></PageCard>;
  if (failure) return <PageCard><ErrorState error={null} onRetry={() => void failure.refetch()} /></PageCard>;
  if (!access) return <PageCard><ForbiddenState description={Files.denied} /></PageCard>;
  return access.platform ? <EnvironmentDetailPage key={access.key} files={access} /> :
    <MemberFiles key={access.key} access={access} />;
}

function MemberFiles({ access }: { access: FilesAccess }) {
  usePageCrumbs([{ label: access.name ?? access.id }, { label: E.sections.files }]);
  return <PageCard>
    <CardHead title={access.name ?? access.id} />
    <EnvDeliveryFilesSection access={access} />
  </PageCard>;
}

export function EnvironmentClusterPage() {
  const { id = "" } = useParams();
  const { loading, failure, access } = useClusterAccess(id);
  if (loading) return <PageCard><Skeleton active /></PageCard>;
  if (failure) return <PageCard><ErrorState error={null} onRetry={() => void failure.refetch()} /></PageCard>;
  if (!access) return <PageCard><ForbiddenState description={KC.denied} /></PageCard>;
  return <ClusterPage key={access.key} access={access} />;
}

function ClusterPage({ access }: { access: ClusterAccess }) {
  const query = useClusterQuery(access);
  if (access.platform) return <EnvironmentDetailPage clusterPage={{ access, query }} />;
  return <MemberCluster access={access} query={query} />;
}

type ClusterProps = { access: ClusterAccess; query: ReturnType<typeof useClusterQuery> };

function MemberCluster({ access, query }: ClusterProps) {
  usePageCrumbs([{ label: access.name ?? access.id }, { label: E.sections.k8s }]);
  return <PageCard>
    <CardHead title={access.name} />
    <EnvK8sSection access={access} query={query} />
  </PageCard>;
}

// 入口权限来自目标环境。仅有环境权限的成员不读取平台环境详情或其它管理分区。
export function EnvironmentDatabasePage() {
  const { id = "" } = useParams();
  const nav = useNavigation(id);
  const me = useMe();
  const envs = useEnvironments();
  const perms = nav.data?.permissions ?? [];
  const actor = me.data?.user.id;
  const env = envs.data?.find((item) => item.id === id);
  if (nav.isLoading || me.isLoading || envs.isLoading) return <PageCard><Skeleton active /></PageCard>;
  const failure = [nav, me, envs].find((q) => q.error);
  if (failure) return <PageCard><ErrorState error={failure.error} title={D.readError} onRetry={() => void failure.refetch()} /></PageCard>;
  if (!actor || !id || nav.data?.environmentId !== id || !perms.includes("env.settings:read")) {
    return <PageCard><ForbiddenState description={D.noPermission} /></PageCard>;
  }
  const access = { actor, write: perms.includes("env.settings:write") };
  const key = JSON.stringify([actor, id, access.write]);
  if (perms.includes("system.environment:read")) return <EnvironmentDetailPage key={key} database={access} />;
  if (!env) return <PageCard><ForbiddenState description={D.noPermission} /></PageCard>;
  return (
    <PageCard>
      <EnvDatabaseSection key={key} env={env} access={access} standalone />
    </PageCard>
  );
}

// Storage bindings use only the target environment's settings grants. Platform readers retain the original editor.
export function EnvironmentStoragePage() {
  const { id = "" } = useParams();
  const nav = useNavigation(id);
  const me = useMe();
  const envs = useEnvironments();
  const actor = me.data?.user.id;
  const env = envs.data?.find(item => item.id === id);
  const permissions = nav.data?.envPermissions ?? nav.data?.permissions ?? [];
  const platform = (nav.data?.platformPermissions ?? nav.data?.permissions ?? []).includes("system.environment:read");
  const access = actor && id && nav.data?.environmentId === id && permissions.includes("env.settings:read")
    ? { actor, write: permissions.includes("env.settings:write") } : null;
  const key = JSON.stringify([id, actor, access?.write]);
  if (nav.isLoading || me.isLoading || envs.isLoading) return <PageCard><Skeleton active /></PageCard>;
  if (nav.error || me.error || !actor) return <PageCard><ForbiddenState description={L.denied} /></PageCard>;
  // 目录包含物理路径，只采用目标环境的明确授权。平台权限不能代替本人会话和环境写权限。
  const directories = id && env && !envs.error && me.data?.user.subjectType === "user" && nav.data?.environmentId === id
    && Array.isArray(nav.data.envPermissions) && nav.data.envPermissions.includes("env.settings:write")
    ? <CollectionDirectories key={"directories:" + key} env={id} name={env.name} production={normalizeEnvClass(env.class) === "production"} />
    : null;
  if (platform) return <EnvironmentDetailPage key={key} storage={access} directories={directories} />;
  if (!env || envs.error || (!access && !directories)) return <PageCard><ForbiddenState description={L.denied} /></PageCard>;
  return (
    <PageCard className={s.integrationPane}>
      {access && <CollectionStorage key={key} standalone env={id} name={env.name} access={access} />}
      {directories}
    </PageCard>
  );
}

export function EnvironmentDetailPage({ database, storage, directories, clusterPage, files }: {
  files?: FilesAccess;
  clusterPage?: ClusterProps;
  database?: DatabaseAccess; storage?: StorageAccess | null; directories?: ReactNode;
}) {
  const { id = "", section = storage === undefined ? "basic" : "storage" } = useParams();
  const envQuery = useSystemEnvironment(id);
  const env = envQuery.data;
  const overview = useEnvIntegration(!clusterPage && env && !envQuery.error ? env.id : "", "k8s_cluster");
  const cluster = clusterPage?.query ?? overview;
  const settings = usePermissions(id);
  const known = SECTIONS.includes(section as EnvSection);
  const sec = files ? "files" : clusterPage ? "k8s" : database ? "database-connections" : section as EnvSection;

  usePageCrumbs([
    env && { label: env.name, to: `/console/admin/environments/${enc(env.id)}/basic` },
    known && { label: sec === "database-connections" ? D.title : E.sections[sec] },
  ]);

  if (!known) return <NotFound />;
  if (files && env && env.id !== id) return <PageCard><ForbiddenState description={Files.denied} /></PageCard>;
  if (clusterPage && env && env.id !== id) return <PageCard><ForbiddenState description={KC.denied} /></PageCard>;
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
                ...(settings.has("env.settings:read") ? [{ key: "database-connections", label: D.title, to: `${base}/database-connections` }] : []),
                { key: "apicall", label: E.sections.apicall, to: `${base}/apicall` },
                { key: "k8s", label: E.sections.k8s, to: `${base}/k8s`, status: clusterStatus(env.id, cluster) },
                { key: "files", label: E.sections.files, to: `${base}/files` },
              ],
            },
          ]}
        />
      </Pane>
      <Pane className={sec === "storage" ? [s.integrationPane, directories && directoryStyles.storage].filter(Boolean).join(" ") : undefined}>
        {sec === "basic" && <EnvBasicSection env={env} />}
        {sec === "members" && <EnvMembersSection envId={env.id} />}
        {sec === "targets" && <EnvTargetsSection envId={env.id} />}
        {sec === "apps" && <EnvAppsSection envId={env.id} />}
        {sec === "registry" && <EnvRegistrySection envId={env.id} />}
        {sec === "storage" && env.id === id && (storage ? (
          <>
            <CollectionStorage env={id} name={env.name} access={storage} />
            {directories}
            <Collapse ghost items={[{ key: "legacy", label: L.legacy, children: <EnvStorageSection envId={id} /> }]} />
          </>
        ) : <>{directories}<EnvStorageSection envId={id} /></>)}
        {database && env.id === id && <EnvDatabaseSection env={env} access={database} />}
        {sec === "apicall" && <EnvApiCallSection envId={env.id} />}
        {sec === "k8s" && clusterPage && <EnvK8sSection {...clusterPage} />}
        {sec === "files" && files && <EnvDeliveryFilesSection access={files} />}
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
