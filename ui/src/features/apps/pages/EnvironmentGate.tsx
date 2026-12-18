// 部署模板、运行分组两张列表共用的环境门（docs/design/页面设计.md 7.4）：先核对本环境的导航权限；
// 同一路由切换环境时保留查询条件，但先去掉原环境的页码。首次访问仍可直接打开分享的页码。
import { useState, type ReactNode } from "react";
import { Navigate, useSearchParams } from "react-router";
import { useNavigation } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useAppId } from "../versions/requests";
import { ErrorState, ForbiddenState } from "@/foundation";

export function EnvironmentGate({ children }: { children: (env: string, app: string | undefined) => ReactNode }) {
  const env = useRequiredEnvId();
  const app = useAppId(env);
  const nav = useNavigation(env);
  const [previous, setPrevious] = useState(env);
  const [params] = useSearchParams();
  if (previous !== env) {
    if (params.has("page")) {
      const next = new URLSearchParams(params);
      next.delete("page");
      return <Navigate replace to={{ search: next.toString() }} />;
    }
    setPrevious(env);
  }
  if (nav.error) return <ErrorState error={nav.error} onRetry={() => void nav.refetch()} />;
  if (nav.data?.environmentId !== env) return <ForbiddenState />;
  return <>{children(env, app)}</>;
}
