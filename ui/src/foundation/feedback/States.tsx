// 空、错、无权限、整页状态（DESIGN.md 5.13）。任何情况下都不显示空白页；空态不用来报错。
// 区块级用组件库 Empty，整页级用组件库 Result（放在填满内容区的卡片里）。
import type { ReactNode } from "react";
import { Button, Empty, Flex, Result, Skeleton, Typography } from "antd";
import { CircleAlert, FileQuestion, Inbox, Lock, RotateCw, SearchX, ServerCrash, Unplug } from "lucide-react";
import { msg } from "@/i18n";
import { Panel } from "../layout/Panel";
import { SmallSize } from "../layout/SmallSize";
import { internalError, renderErrorText } from "./RequestError";
import { isApiError } from "@/lib/request/errors";
import s from "./states.module.css";

interface BlockProps {
  icon?: ReactNode;
  title: ReactNode;
  description?: ReactNode;
  action?: ReactNode;
  /** 出错时是 alert，其余是 status */
  role?: "status" | "alert";
  /** 小卡片里（图表卡片等内容高度固定的地方）：不要图标，上下少留白，状态和内容差不多高，卡片不会因为没数据变高 */
  compact?: boolean;
}

/**
 * 区块级状态：48px 圆底里的 24px 线性图标、标题、一行说明、可选的一个按钮（默认尺寸；compact 小卡片里自动是小号，5.1）。
 * 放在卡片里时在所在区域垂直居中，卡片体里只有它时撑满卡片；页面直接返回它（不在任何卡片里）时，
 * 全局样式 hi-state 让它显示成一张填满内容区的卡片，不会露出半页背景。
 */
export function BlockState({ icon, title, description, action, role = "status", compact }: BlockProps) {
  return (
    <div role={role} className={`${s.block}${compact ? " " + s.compact : ""} hi-state`}>
    <Empty
      image={compact ? false : <span className={s.blockIcon}>{icon ?? <Inbox size={24} aria-hidden />}</span>}
      styles={{ image: compact ? { display: "none" } : { height: "auto", marginBottom: 8 } }}
      description={
        <>
          <Typography.Text strong>{title}</Typography.Text>
          {description && <Typography.Paragraph type="secondary" className={s.blockDesc}>{description}</Typography.Paragraph>}
        </>
      }
    >
      {/* 几个出路排成一组、居中、间距 8；页面直接传按钮，不用自己包一层 */}
      {action && <Flex justify="center" align="center" gap={8} wrap>{compact ? <SmallSize>{action}</SmallSize> : action}</Flex>}
    </Empty>
    </div>
  );
}

/** 还没有数据：“暂无工程”加下一步；有权限时附主操作。 */
export function EmptyState({ title, description, action, compact }: Omit<BlockProps, "icon" | "role">) {
  return <BlockState icon={<Inbox size={24} aria-hidden />} title={title} description={description} action={action} compact={compact} />;
}

/** 筛选无结果：“未找到匹配的工程”，附“清除筛选”。 */
export function NoMatchState({ title, onClear }: { title: ReactNode; onClear?: () => void }) {
  return (
    <BlockState
      icon={<SearchX size={24} aria-hidden />}
      title={title}
      action={onClear && <Button onClick={onClear}>{msg.common.clearFilters}</Button>}
    />
  );
}

/** 读取失败：错误原因和状态码，附“重试”。 */
export function ErrorState({ error, onRetry, title, compact }: { error: unknown; onRetry?: () => void; title?: ReactNode; compact?: boolean }) {
  let desc: ReactNode = msg.common.errors.network;
  if (isApiError(error)) {
    if (error.status === 403) return <ForbiddenState description={error.message} compact={compact} />;
    const failure = internalError(error);
    desc = failure?.content ?? failure?.text
      ?? (error.status >= 500 && !error.message ? msg.common.errors.serviceUnavailable(error.status) : error.message);
  } else if (error instanceof Error && error.message) {
    desc = error.message;
  }
  return (
    <BlockState
      role="alert"
      compact={compact}
      icon={<CircleAlert size={24} aria-hidden />}
      title={title ?? msg.common.errors.readFailed}
      description={desc}
      action={onRetry && <Button icon={<RotateCw size={14} aria-hidden />} onClick={onRetry}>{msg.common.retry}</Button>}
    />
  );
}

/** 无权限（区块）：需要什么角色、找谁开通。 */
export function ForbiddenState({ description, compact }: { description?: ReactNode; compact?: boolean }) {
  return (
    <BlockState
      compact={compact}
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

/** 整页加载：撑满内容区的卡片里放骨架屏。页面还没有任何内容时用它，不留半页空白。 */
export function PageLoading({ rows = 8 }: { rows?: number }) {
  return (
    <Panel>
      <div role="status" aria-busy="true" aria-label={msg.common.loading}>
        <Skeleton active paragraph={{ rows }} />
      </div>
    </Panel>
  );
}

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
    <Panel>
      <div role={kind === "crash" || kind === "error" ? "alert" : "status"} className={s.page}>
      <Result
        icon={<span className={s.pageIcon}>{PAGE_ICON[kind]}</span>}
        title={title ?? t}
        subTitle={
          (body || code) && (
            <>
              {body && (kind === "error" ? renderErrorText(body) : body)}
              {code && <Typography.Text type="secondary" className={s.code}>{code}</Typography.Text>}
            </>
          )
        }
        extra={actions}
      />
      </div>
    </Panel>
  );
}
