import { useQuery } from "@tanstack/react-query";
import { api, enc } from "@/lib/request/client";
import { envApi } from "@/lib/env";

interface ProductVersion {
  id: string;
  product: string;
  version: string;
  scope: string;
  status?: string;
  envId?: string;
  services?: { name: string; deployMode: string }[];
}

interface SnapshotOwner {
  envId: string;
  product: string;
  name: string;
  paramSnapshotId?: string;
}

export function useManifestProjects(env: string) {
  return useQuery({
    queryKey: [env, "delivery", "projects"],
    queryFn: ({ signal }) => api.get<{ items: SnapshotOwner[] }>(envApi(env, "/delivery/projects"), { query: { limit: 200 }, signal }),
    select: (data) => data.items ?? [],
  });
}

// 环境列表只含就绪版本，服务目录在版本详情中。一次只读选中的版本。
export function visibleVersions(env: string, versions: ProductVersion[], sourceId?: string) {
  const visible = versions.filter((v) =>
    (v.status === undefined || v.status === "ready") &&
    (v.scope === "platform" || (v.scope === "env_local" && v.envId === env)));
  const source = visible.find((v) => v.id === sourceId);
  return source ? visible.filter((v) => v.product === source.product) : visible;
}

export function containerServices(env: string, selected?: ProductVersion, detail?: ProductVersion) {
  if (!selected || !detail || selected.id !== detail.id || selected.product !== detail.product ||
      selected.scope !== detail.scope || !visibleVersions(env, [detail]).length) return [];
  return [...new Set(detail.services?.filter((s) => s.deployMode === "container" && s.name).map((s) => s.name))];
}

export function useManifestCatalog(env: string, versionId: string, sourceId?: string) {
  const list = useQuery({
    queryKey: [env, "delivery", "versions"],
    queryFn: ({ signal }) => api.get<{ items: ProductVersion[] }>(envApi(env, "/product-versions"), { query: { limit: 200 }, signal }),
    select: (data) => data.items ?? [],
  });
  const versions = visibleVersions(env, list.data ?? [], sourceId);
  const selected = versionId ? versions.find((v) => v.id === versionId)
    : versions.find((v) => v.id === sourceId) ?? versions[0];
  const detail = useQuery({
    queryKey: ["platform", "delivery", "version", selected?.id],
    queryFn: ({ signal }) => api.get<ProductVersion>(`/system/product-versions/${enc(selected?.id ?? "")}`, { signal }),
    enabled: !list.error && !!selected,
  });
  const error = list.error ?? detail.error;
  return {
    selected, error, loading: list.isLoading || detail.isLoading,
    retry: () => void (list.error ? list.refetch() : detail.refetch()),
    options: versions.map((v) => ({ value: v.id, label: `${v.version} · ${v.product}` })),
    services: error ? [] : containerServices(env, selected, detail.data),
  };
}
