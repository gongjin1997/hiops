// 空、错、无权限、整页状态（DESIGN.md 5.27）。任何情况下都不显示空白页；空态不用来报错。
import type { ReactNode } from "react";
import { Button } from "antd";
import { CircleAlert, FileQuestion, Inbox, Lock, RotateCw, SearchX, ServerCrash, Unplug } from "lucide-react";
import { msg } from "@/i18n";
import { internalError, renderErrorText } from "@/components/Notice/RequestError";
import { isApiError } from "@/lib/request/errors";
import s from "./states.module.css";

interface BlockProps {
  icon?: ReactNode;
  title: ReactNode;
  description?: ReactNode;
  action?: ReactNode;
}

/** 区块级状态：48px 圆底里的 24px 线性图标、标题、一行说明、可选的一个小号按钮。 */
export function BlockState({ icon, title, description, action }: BlockProps) {
  return (
    <div className={s.block} role="status">
      <div className={s.blockIcon}>{icon ?? <Inbox size={24} aria-hidden />}</div>
      <div className={s.blockTitle}>{title}</div>
      {description && <div className={s.blockDesc}>{description}</div>}
      {action && <div className={s.blockAction}>{action}</div>}
    </div>
  );
}

/** 还没有数据：“暂无工程”加下一步；有权限时附主操作。 */
export function EmptyState({ title, description, action }: Omit<BlockProps, "icon">) {
  return <BlockState icon={<Inbox size={24} aria-hidden />} title={title} description={description} action={action} />;
}

/** 筛选无结果：“未找到匹配的工程”，附“清除筛选”。 */
export function NoMatchState({ title, onClear }: { title: ReactNode; onClear?: () => void }) {
  return (
    <BlockState
      icon={<SearchX size={24} aria-hidden />}
      title={title}
      action={onClear && <Button size="small" onClick={onClear}>{msg.common.clearFilters}</Button>}
    />
  );
}

/** 读取失败：错误原因和状态码，附“重试”。 */
export function ErrorState({ error, onRetry, title }: { error: unknown; onRetry?: () => void; title?: ReactNode }) {
  let desc: ReactNode = msg.common.errors.network;
  if (isApiError(error)) {
    if (error.status === 403) return <ForbiddenState description={error.message} />;
    const failure = internalError(error);
    desc = failure?.content ?? failure?.text
      ?? (error.status >= 500 && !error.message ? msg.common.errors.serviceUnavailable(error.status) : error.message);
  } else if (error instanceof Error && error.message) {
    desc = error.message;
  }
  return (
    <div role="alert" style={{ display: "contents" }}>
      <BlockState
        icon={<CircleAlert size={24} aria-hidden />}
        title={title ?? msg.common.errors.readFailed}
        description={desc}
        action={onRetry && <Button size="small" icon={<RotateCw size={14} aria-hidden />} onClick={onRetry}>{msg.common.retry}</Button>}
      />
    </div>
  );
}

/** 无权限（区块）：需要什么角色、找谁开通。 */
export function ForbiddenState({ description }: { description?: ReactNode }) {
  return (
    <BlockState
      icon={<Lock size={24} aria-hidden />}
      title={msg.shell.states.forbiddenBlockTitle}
      description={description ?? msg.shell.states.forbiddenPageBody}
    />
  );
}

export type PageStateKind = "forbidden" | "notFound" | "envGone" | "noEnv" | "crash" | "objectGone" | "error";

interface PageStateProps {
  kind: PageStateKind;
  title?: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  code?: string;
}

const PAGE_ICON: Record<PageStateKind, ReactNode> = {
  forbidden: <Lock size={64} strokeWidth={1.2} aria-hidden />,
  notFound: <FileQuestion size={64} strokeWidth={1.2} aria-hidden />,
  envGone: <Unplug size={64} strokeWidth={1.2} aria-hidden />,
  noEnv: <Unplug size={64} strokeWidth={1.2} aria-hidden />,
  crash: <ServerCrash size={64} strokeWidth={1.2} aria-hidden />,
  objectGone: <FileQuestion size={64} strokeWidth={1.2} aria-hidden />,
  error: <CircleAlert size={64} strokeWidth={1.2} aria-hidden />,
};

/** 整页级状态：内容区里没有任何可用内容时，放在撑满的卡片里。 */
export function PageState({ kind, title, description, actions, code }: PageStateProps) {
  const S = msg.shell.states;
  const defaults: Record<PageStateKind, [ReactNode, ReactNode]> = {
    forbidden: [S.forbiddenPageTitle, S.forbiddenPageBody],
    notFound: [S.notFoundTitle, S.notFoundBody],
    envGone: [S.envGoneTitle, S.envGoneBody],
    noEnv: [S.noEnvTitle, S.noEnvBody],
    crash: [S.crashTitle, S.crashBody],
    objectGone: [S.notFoundTitle, null],
    error: [S.loadFailedTitle, null],
  };
  const [t, d] = defaults[kind];
  const body = description ?? d;
  return (
    <div className={s.page} role={kind === "crash" || kind === "error" ? "alert" : "status"}>
      <div className={s.pageIcon}>{PAGE_ICON[kind]}</div>
      <div className={s.pageTitle}>{title ?? t}</div>
      {body && <div className={s.pageDesc}>{kind === "error" ? renderErrorText(body) : body}</div>}
      {code && <div className={s.code}>{code}</div>}
      {actions && <div className={s.pageActions}>{actions}</div>}
    </div>
  );
}
