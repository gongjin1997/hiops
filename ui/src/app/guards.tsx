// 路由守卫与整页状态（DESIGN.md 9.3 第 3、5 条）。
import { useEffect, useState } from "react";
import { Navigate, Outlet, useLocation, useNavigate, useRouteError } from "react-router";
import { Button, Spin } from "antd";
import { msg } from "@/i18n";
import { PageState } from "@/components/States/States";
import { loginUrl, useMe, usePermissions } from "@/lib/auth";
import { useEnvId, useEnvironments } from "@/lib/env";
import { isApiError } from "@/lib/request/errors";
import { enc } from "@/lib/request/client";
import s from "./app.module.css";

/** 未登录跳登录页并带返回地址。 */
export function RequireSession() {
  const me = useMe();
  const location = useLocation();
  if (me.isLoading) {
    return (
      <div className={s.boot} role="status" aria-label={msg.common.loading}>
        <Spin />
      </div>
    );
  }
  if (me.error) {
    if (isApiError(me.error) && me.error.status === 401) {
      return <Navigate to={loginUrl(location.pathname + location.search)} replace />;
    }
    return (
      <div className={s.boot}>
        <PageState kind="error" description={me.error instanceof Error ? me.error.message : undefined}
          actions={<Button onClick={() => void me.refetch()}>{msg.common.retry}</Button>} />
      </div>
    );
  }
  return <Outlet />;
}

/** /console：进入会话默认环境的运维总览；没有任何环境时显示“尚未分配环境”。 */
export function ConsoleIndex() {
  const envs = useEnvironments();
  const navigate = useNavigate();
  const first = envs.data?.[0];
  useEffect(() => {
    if (first) navigate(`/console/env/${enc(first.id)}/home`, { replace: true });
  }, [first, navigate]);
  if (envs.isLoading || first) return null;
  return <Navigate to="/console/admin" replace />;
}

/** 平台级首页：系统管理没有自己的页面，进入第一个有权限的二级菜单；都没有时说明还没有分配环境。 */
export function AdminIndex() {
  const envs = useEnvironments();
  const perms = usePermissions(envs.data?.[0]?.id);
  const order: [string, string][] = [
    ["system.environment:read", "environments"],
    ["system.user:read", "users"],
    ["system.role:read", "roles"],
    ["system.menu:write", "navigation"],
    ["system.integration:read", "integrations"],
    ["system.oplog:read", "operation-log"],
    ["system.upgrade:execute", "upgrade"],
  ];
  if (perms.loading || envs.isLoading) return null;
  const target = order.find(([p]) => perms.has(p));
  if (target) return <Navigate to={`/console/admin/${target[1]}`} replace />;
  return <PageState kind="noEnv" />;
}

/** 环境内页面的进入条件：需要页面声明的任一权限项，否则显示无权限状态。 */
export function RequirePerm({ any, children }: { any: string[]; children: React.ReactNode }) {
  const env = useEnvId();
  const envs = useEnvironments();
  const perms = usePermissions(env ?? envs.data?.[0]?.id);
  if (perms.loading) return null;
  if (any.length && !perms.any(...any)) {
    return <PageState kind="forbidden" actions={env ? <BackHome env={env} /> : undefined} />;
  }
  return <>{children}</>;
}

function BackHome({ env }: { env: string }) {
  const navigate = useNavigate();
  return <Button onClick={() => navigate(`/console/env/${enc(env)}/home`)}>{msg.shell.states.backHome}</Button>;
}

/** 页面不存在。 */
export function NotFound() {
  const navigate = useNavigate();
  const env = useEnvId();
  return (
    <PageState
      kind="notFound"
      actions={<Button onClick={() => navigate(env ? `/console/env/${enc(env)}/home` : "/console")}>{msg.shell.states.backHome}</Button>}
    />
  );
}

/** 路由级错误边界：一个页面崩溃不影响外壳；给出错误编号，可以复制给管理员。 */
export function RouteError() {
  const error = useRouteError();
  const [id] = useState(() => `ERR-${Date.now().toString(36).toUpperCase()}`);
  useEffect(() => {
    console.error(id, error);
  }, [id, error]);
  if (isApiError(error) && error.status === 403) return <PageState kind="forbidden" />;
  if (isApiError(error) && error.status === 404) return <NotFound />;
  return (
    <PageState
      kind="crash"
      code={id}
      actions={
        <>
          <Button onClick={() => void navigator.clipboard?.writeText(id)}>{msg.shell.states.copyErrorId}</Button>
          <Button type="primary" onClick={() => window.location.reload()}>{msg.shell.states.reload}</Button>
        </>
      }
    />
  );
}
