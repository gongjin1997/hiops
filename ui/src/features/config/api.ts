// 配置管理分组的接口（只调用 /api/v1；类型对照 Go 处理函数手写，OpenAPI 里只有路径）。
// 配置中心、基础数据：internal/configcenter/api_v1.go；配置文件：internal/release/catalog.go；
// 数据字典：internal/configcenter/unified_dictionary.go；部署目标：internal/environment/environment.go（/settings）。
import type { Access } from "./dictionary/access";
import { safeItem } from "./dictionary/model";
import { readSpace } from "./dictionary/service";
import type { ManifestPreview, ManifestPreviewRequest } from "@/api/schema";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, enc } from "@/lib/request/client";
import { envApi } from "@/lib/env";

// ---------- 配置中心 ----------

export interface ConfigLabel {
  id: string;
  name: string;
  environment?: string;
  description?: string;
  appId?: string;
  lastUpdatedBy?: string;
  lastUpdatedDate?: string;
}

export interface ConfigItem {
  id: string;
  key: string;
  labelId?: string;
  confId?: string;
  value: string;
  sensitive: boolean;
  hasValue: boolean;
  description?: string;
  appId?: string;
  updatedBy?: string;
  updatedAt?: string;
}

export interface ConfigItemInput {
  labelId: string;
  key: string;
  value: string;
  secretValue: string;
  sensitive: boolean;
  description: string;
}

export interface ConfigItemRevision {
  revision: number;
  body: { key?: string; value?: string; sensitive?: boolean; description?: string };
  actor: string;
  createdAt: string;
}

interface Listed<T> {
  items: T[];
  total?: number;
}

export const configKeys = {
  labels: (env: string) => [env, "config", "labels"] as const,
  items: (env: string) => [env, "config", "items"] as const,
  item: (env: string, id: string) => [env, "config", "items", id] as const,
  history: (env: string, id: string) => [env, "config", "items", id, "history"] as const,
  files: (env: string) => [env, "config", "files"] as const,
  fileHistory: (env: string, id: string) => [env, "config", "files", id, "versions"] as const,
  manifests: (env: string) => [env, "config", "k8s-manifests"] as const,
  manifestRevs: (env: string, service: string) => [env, "config", "k8s-manifests", service] as const,
  settings: (env: string) => [env, "config", "settings"] as const,
  masterData: (env: string) => [env, "config", "master-data"] as const,
  dictionary: (env: string, ns: string) => [env, "config", "dictionaries", ns] as const,
};

export function useConfigLabels(env: string) {
  return useQuery({
    queryKey: configKeys.labels(env),
    queryFn: () => api.get<Listed<ConfigLabel>>(envApi(env, "/config-center/labels")),
  });
}

/** 列表最多返回 200 条（后端上限）；关键字和分组在前端筛。 */
export function useConfigItems(env: string) {
  return useQuery({
    queryKey: configKeys.items(env),
    queryFn: () => api.get<Listed<ConfigItem>>(envApi(env, "/config-center/items")),
    placeholderData: keepPreviousData,
  });
}

export function useConfigItemHistory(env: string, id: string) {
  return useQuery({
    queryKey: configKeys.history(env, id),
    queryFn: () => api.get<Listed<ConfigItemRevision>>(envApi(env, `/config-center/items/${enc(id)}/history`)),
    enabled: !!id,
  });
}

export const configApi = {
  createLabel: (env: string, body: { name: string; environment: string; description: string }) =>
    api.post<ConfigLabel>(envApi(env, "/config-center/labels"), body),
  deleteLabel: (env: string, id: string) => api.delete<unknown>(envApi(env, `/config-center/labels/${enc(id)}`)),
  createItem: (env: string, body: ConfigItemInput) => api.post<ConfigItem>(envApi(env, "/config-center/items"), body),
  updateItem: (env: string, id: string, body: ConfigItemInput) => api.put<ConfigItem>(envApi(env, `/config-center/items/${enc(id)}`), body),
  deleteItem: (env: string, id: string) => api.delete<unknown>(envApi(env, `/config-center/items/${enc(id)}`)),
  /** 查看加密内容的明文：需要 config.item:reveal，服务端记审计；结果不缓存。 */
  revealItem: (env: string, id: string) => api.post<{ id: string; key: string; value: string }>(envApi(env, `/config-center/items/${enc(id)}/reveal`), {}),
};

// ---------- 配置文件 ----------

export interface ConfigFile {
  id: string;
  name: string;
  /** 部署目标的标识（如 staging） */
  environment: string;
  version: number;
  versionId: string;
  content: string;
  /** 绑定的应用标识；为空时同一部署目标下的应用都能用。创建后不能更改。 */
  application?: string;
}

export interface DeployTarget {
  slug: string;
  name: string;
  protected: boolean;
}

export function useConfigFiles(env: string) {
  return useQuery({
    queryKey: configKeys.files(env),
    queryFn: () => api.get<Listed<ConfigFile>>(envApi(env, "/configs")),
  });
}

export function useConfigFileVersions(env: string, id: string | undefined) {
  return useQuery({
    queryKey: configKeys.fileHistory(env, id ?? ""),
    queryFn: () => api.get<Listed<ConfigFile>>(envApi(env, `/configs/${enc(id ?? "")}/versions`)),
    enabled: !!id,
  });
}

/** 本环境的部署目标（环境设置里的 environments）。 */
export function useDeployTargets(env: string) {
  return useQuery({
    queryKey: configKeys.settings(env),
    queryFn: () => api.get<{ environments: DeployTarget[]; applications: { slug: string; name: string; archived?: boolean }[] }>(envApi(env, "/settings")),
    staleTime: 60_000,
  });
}

export const fileApi = {
  create: (env: string, body: { name: string; environment: string; application?: string; content: string }) => api.post<ConfigFile>(envApi(env, "/configs"), body),
  update: (env: string, id: string, body: { expectedVersion: number; content: string }) => api.put<ConfigFile>(envApi(env, `/configs/${enc(id)}`), body),
};

// ---------- 容器清单修订（P5-20 第 4 项 / B24） ----------

export interface K8sManifestRevision {
  id: string;
  envId: string;
  serviceName: string;
  revision: number;
  status: "active" | "pending" | "superseded" | "ignored";
  content: string;
  contentSha256: string;
  sourceKind: string;
  sourceVersionId?: string;
  sourceVersion?: string;
  summary?: string;
  createdBy?: string;
  decidedBy?: string;
  decidedAt?: string | null;
  createdAt: string;
}

export interface EnvK8sManifestSummary {
  serviceName: string;
  activeRevision?: K8sManifestRevision;
  pendingCount: number;
  latestPending?: K8sManifestRevision;
  totalRevisions: number;
  lastRenderDigest?: string;
}

export function useK8sManifests(env: string, enabled = true) {
  return useQuery({
    queryKey: configKeys.manifests(env),
    queryFn: () => api.get<Listed<EnvK8sManifestSummary>>(envApi(env, "/k8s/manifests")),
    enabled: !!env && enabled,
  });
}

export function useK8sManifestRevisions(env: string, service: string | undefined) {
  return useQuery({
    queryKey: configKeys.manifestRevs(env, service ?? ""),
    queryFn: () => api.get<Listed<K8sManifestRevision>>(envApi(env, `/k8s/manifests/${enc(service ?? "")}/revisions`)),
    enabled: !!env && !!service,
  });
}

export const k8sManifestApi = {
  preview: (env: string, service: string, body: ManifestPreviewRequest, signal: AbortSignal) =>
    api.post<ManifestPreview>(envApi(env, `/k8s/manifests/${enc(service)}/preview`), body, { signal }),
  create: (env: string, service: string, body: { content: string; summary?: string }, signal?: AbortSignal) =>
    api.post<K8sManifestRevision>(envApi(env, `/k8s/manifests/${enc(service)}/revisions`), body,
      signal ? { signal, expectedStatus: 201, get skipAuthRedirect() { return signal.aborted; } } : undefined),
  adopt: (env: string, service: string, id: string) =>
    api.post<K8sManifestRevision>(envApi(env, `/k8s/manifests/${enc(service)}/revisions/${enc(id)}/adopt`), {}),
  ignore: (env: string, service: string, id: string) =>
    api.post<K8sManifestRevision>(envApi(env, `/k8s/manifests/${enc(service)}/revisions/${enc(id)}/ignore`), {}),
};

// ---------- 基础数据 ----------

export interface MasterDataNode {
  id: string;
  sourceType: string;
  sourceName: string;
  parentId?: string;
  sourceParentId?: string;
  code?: string;
  description?: string;
  appId?: string;
  updatedBy?: string;
  createDate?: string;
}

export interface MasterDataInput {
  sourceType: string;
  sourceName: string;
  parentId: string;
  code: string;
  description: string;
}

export function useMasterData(env: string) {
  return useQuery({
    queryKey: configKeys.masterData(env),
    queryFn: () => api.get<Listed<MasterDataNode>>(envApi(env, "/master-data")),
  });
}

export const masterDataApi = {
  create: (env: string, body: MasterDataInput) => api.post<MasterDataNode>(envApi(env, "/master-data"), body),
  update: (env: string, id: string, body: MasterDataInput) => api.put<MasterDataNode>(envApi(env, `/master-data/${enc(id)}`), body),
  remove: (env: string, id: string) => api.delete<unknown>(envApi(env, `/master-data/${enc(id)}`)),
};

// ---------- 数据字典 ----------

export type DictSpace = "platform" | "delivery";

export interface DictItem {
  encrypted?: boolean;
  id: string;
  dicId: number;
  namespace: DictSpace;
  parentId: string;
  parentCode: string;
  type?: string;
  code: string;
  name: string;
  value?: string;
  orderNum?: number;
  description?: string;
  extValue1?: string;
  extValue2?: string;
  extValue3?: string;
  extValue4?: string;
  remark?: string;
  updatedBy?: string;
  updatedAt?: string;
}

export interface DictInput {
  namespace?: DictSpace;
  parentId: string;
  parentCode: string;
  type: string;
  code: string;
  name: string;
  value?: string;
  orderNum?: number;
  description?: string;
  extValue1?: string;
  extValue2?: string;
  extValue3?: string;
  extValue4?: string;
}

export function useDictionary(s: Access) {
  return useQuery({
    queryKey: [...configKeys.dictionary(s.env, s.space), s.key],
    queryFn: ({ signal }) => readSpace(s, signal),
    gcTime: 0, staleTime: 0, retry: false, refetchOnWindowFocus: false,
  });
}

export const dictApi = {
  create: (env: string, body: DictInput) => api.post<DictItem>(envApi(env, "/dictionaries"), body)
    .then(row => safeItem(row, env, body.namespace ?? row.namespace)),
  update: (env: string, id: string, body: DictInput) => api.put<DictItem>(envApi(env, `/dictionaries/${enc(id)}`), body)
    .then(row => safeItem(row, env, body.namespace ?? row.namespace)),
  remove: (env: string, id: string) => api.delete<unknown>(envApi(env, `/dictionaries/${enc(id)}`)),
};
