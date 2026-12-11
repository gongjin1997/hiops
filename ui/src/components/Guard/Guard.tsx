// 页面级的权限守卫与“页面不存在”（DESIGN.md 9.3 第 3 条、5.27、8.7）。
// 进入页面需要页面声明的任一权限项；没有时显示无权限状态。隐藏按钮只为界面整洁，安全由服务端保证。
import type { ReactNode } from "react";
import { useNavigate } from "react-router";
import { Button } from "antd";
import { msg } from "@/i18n";
import { PageState } from "@/components/States/States";
import { usePermissions } from "@/lib/auth";
import { useEnvId, useEnvironments } from "@/lib/env";
import { enc } from "@/lib/request/client";

function BackHome({ env }: { env?: string }) {
  const navigate = useNavigate();
  return <Button onClick={() => navigate(env ? `/console/env/${enc(env)}/home` : "/console")}>{msg.shell.states.backHome}</Button>;
}

export function RequirePerm({ any, children }: { any: string[]; children: ReactNode }) {
  const env = useEnvId();
  const envs = useEnvironments();
  const perms = usePermissions(env ?? envs.data?.[0]?.id);
  if (perms.loading) return null;
  if (any.length && !perms.any(...any)) return <PageState kind="forbidden" actions={<BackHome env={env} />} />;
  return <>{children}</>;
}

export function NotFound() {
  const env = useEnvId();
  return <PageState kind="notFound" actions={<BackHome env={env} />} />;
}

/** 对象不存在：“工程不存在或已被删除”，附“返回工程列表”。 */
export function ObjectGone({ what, listLabel, listTo }: { what: string; listLabel: string; listTo: string }) {
  const navigate = useNavigate();
  return (
    <PageState
      kind="objectGone"
      title={msg.shell.states.objectGone(what)}
      actions={<Button onClick={() => navigate(listTo)}>{msg.shell.states.backToList(listLabel)}</Button>}
    />
  );
}
