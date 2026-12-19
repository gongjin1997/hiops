// 环境上下文（DESIGN.md 2.9）：页面的环境只取自地址；所有业务请求显式带环境；切换后留在原处。
import { useQuery } from "@tanstack/react-query";
import { useParams } from "react-router";
import { api, enc } from "@/lib/request/client";
import { msg } from "@/i18n";
import type { Tone } from "@/lib/status";

export type EnvClass = "production" | "staging" | "development" | "custom";

export interface Environment {
  id: string;
  name: string;
  class: EnvClass | string;
  role: string;
  appId: string;
  defaultTarget: string;
  legacyDelivery: boolean;
  /** 会话的默认环境（列表第一项） */
  selected: boolean;
}

export const envKeys = { list: ["environments"] as const };

/** 环境内接口的路径前缀：/environments/{env}（环境 ID 做 URL 编码）。 */
export const envApi = (env: string, sub = ""): string => `/environments/${enc(env)}${sub}`;

/** 环境内页面的地址前缀：/console/env/{env}。 */
export const envHref = (env: string, sub = ""): string => `/console/env/${enc(env)}${sub ? (sub.startsWith("/") ? sub : `/${sub}`) : ""}`;

export function useEnvironments() {
  return useQuery({
    queryKey: envKeys.list,
    queryFn: () => api.get<Environment[]>("/environments"),
    staleTime: 60_000,
  });
}

/** 地址里的环境 ID（已解码）。平台级页面返回 undefined。 */
export function useEnvId(): string | undefined {
  const { env } = useParams();
  return env;
}

/** 地址里的环境 ID；只能在环境内页面里用。 */
export function useRequiredEnvId(): string {
  const env = useEnvId();
  if (!env) throw new Error("useRequiredEnvId must be used under /console/env/:env");
  return env;
}

export function useCurrentEnvironment(): { env: Environment | undefined; loading: boolean } {
  const id = useEnvId();
  const q = useEnvironments();
  return { env: q.data?.find((e) => e.id === id), loading: q.isLoading };
}

/** 更新会话默认环境（只决定地址里没有环境时落到哪里，不决定显示哪份数据）。 */
export const selectSessionEnvironment = (environmentId: string) =>
  api.post<void>("/session/environment", { environmentId });

/** 环境类型的固定视觉：颜色之外必须有文字（2.9 第 6 条）。 */
export const ENV_CLASS_TONE: Record<EnvClass, Tone> = {
  production: "error",
  staging: "warning",
  development: "success",
  custom: "neutral",
};

export const normalizeEnvClass = (c: string | undefined): EnvClass =>
  c === "production" || c === "staging" || c === "development" ? c : "custom";

/** 生产环境 L3 二次确认参数（DESIGN.md 8.3 & Z6）：非生产环境返回空字段，生产环境要求输入环境名称确认。 */
export function productionConfirmMeta(envObj: Environment | undefined, fallbackEnvId: string): {
  isProd: boolean;
  confirmEnvironment?: string;
  confirmProps: {
    danger?: boolean;
    typeToConfirm?: string;
    typeKind?: "environment";
    productionLabel?: string;
  };
} {
  const isProd = normalizeEnvClass(envObj?.class) === "production";
  if (!isProd) return { isProd: false, confirmEnvironment: undefined, confirmProps: {} };
  const name = envObj?.name || fallbackEnvId;
  return {
    isProd: true,
    confirmEnvironment: name,
    confirmProps: {
      danger: true,
      typeToConfirm: name,
      typeKind: "environment",
      productionLabel: msg.common.productionTarget(name),
    },
  };
}

/** 环境面板的排序：生产、预发布、开发、自定义，同类按名称。 */
export function sortEnvironments(list: Environment[]): Environment[] {
  const rank: Record<EnvClass, number> = { production: 0, staging: 1, development: 2, custom: 3 };
  return [...list].sort((a, b) => {
    const d = rank[normalizeEnvClass(a.class)] - rank[normalizeEnvClass(b.class)];
    return d !== 0 ? d : a.name.localeCompare(b.name, "zh-CN");
  });
}

/**
 * 切换环境后的地址：停留在同一个页面；对象详情页的对象不跨环境，回到所属列表（导航项的路径）。
 * listPath 是当前页所属导航项的完整路径（不含环境前缀），如 delivery/projects。
 */
export function switchEnvPath(pathname: string, search: string, toEnv: string, listPath: string | null): string {
  const m = pathname.match(/^\/console\/env\/[^/]+(\/.*)?$/);
  const enc = encodeURIComponent(toEnv);
  if (!m) return `/console/env/${enc}/home`;
  const rest = (m[1] ?? "/home").replace(/^\//, "");
  if (listPath && rest !== listPath && rest.startsWith(`${listPath}/`)) {
    // 子路径：页签和分区（如 params/certs）可以保留；对象详情（含数字或编号的段）回到列表
    const tail = rest.slice(listPath.length + 1);
    const first = tail.split("/")[0] ?? "";
    const isObject = first === "new" || /\d/.test(first) || first.length > 24;
    if (isObject) return `/console/env/${enc}/${listPath}`;
  }
  if (rest === "ops/runs" && pathname !== `/console/env/${enc}/ops/runs`) {
    // 总览带入的日期只属于原环境，切换时同时清掉该批次的分页位置。
    const query = new URLSearchParams(search);
    if (query.has("range") || query.has("from") || query.has("to")) {
      for (const key of ["range", "from", "to", "page", "before"]) query.delete(key);
      // URLSearchParams.size 要 Chrome 113，基线是 92。
      const qs = query.toString();
      search = qs ? "?" + qs : "";
    }
  }
  return `/console/env/${enc}/${rest}${search}`;
}
