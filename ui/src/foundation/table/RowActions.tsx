// 行内操作与名称链接（DESIGN.md 5.6）：行内操作一律是小号链接按钮（高 24），最多 3 个可见，其余收进“更多”。
import { useEffect, useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Link, useHref, useLinkClickHandler } from "react-router";
import { Button, Dropdown, Flex, Tooltip, Typography, type MenuProps } from "antd";
import { Ellipsis } from "lucide-react";
import { msg } from "@/i18n";
import s from "./dataTable.module.css";

/** 名称列：进入详情的链接（整行不可点，避免误触）。不换页、只在本页打开详情时传 onClick（渲染成按钮，
 *  pressed 表示当前打开的是这一行）。 */
export function NameLink({ to, onClick, pressed, icon, children }: {
  to?: string; onClick?: () => void; pressed?: boolean; icon?: ReactNode; children: ReactNode;
}) {
  if (to !== undefined) return <Link to={to} className={s.name}>{icon}{children}</Link>;
  return <Button type="link" className={s.nameButton} icon={icon} aria-pressed={pressed} onClick={onClick}>{children}</Button>;
}

/** 行内操作。去别的页面时写 to（渲染成链接，能在新标签页打开），其余写 onClick。
 *  禁用时必须写原因（disabledReason）：可见的按钮悬停显示，“更多”菜单里直接写在名称下面。 */
export type RowActionDef = {
  key: string;
  label: ReactNode;
  danger?: boolean;
} & ({ onClick: () => void; to?: undefined } | { to: string; onClick?: undefined }) & ({ disabled?: false; disabledReason?: undefined } | { disabled: boolean; disabledReason: string });

/** 把操作转成下拉菜单项（行内“更多”、侧栏列表项的“更多”共用）：危险操作前加分割线；禁用项在名称下面写原因。 */
export function actionMenuItems(actions: (RowActionDef | false | null | undefined)[]): NonNullable<MenuProps["items"]> {
  const list = actions.filter(Boolean) as RowActionDef[];
  return list.flatMap((a, i) => {
    const label = a.disabled ? (
      <Flex vertical gap={2} className={s.moreItem}>
        <span>{a.label}</span>
        <Typography.Text type="secondary" className={s.moreReason}>{a.disabledReason}</Typography.Text>
      </Flex>
    ) : a.to !== undefined ? <Link to={a.to}>{a.label}</Link> : a.label;
    const item = { key: a.key, label, danger: a.danger, disabled: a.disabled, onClick: a.onClick };
    return a.danger && i > 0 && !list[i - 1]?.danger ? [{ type: "divider" as const, key: `d-${a.key}` }, item] : [item];
  });
}

function ActionLink({ to, children }: { to: string; children: ReactNode }) {
  const onClick = useLinkClickHandler<HTMLElement>(to);
  return <Button type="link" size="small" className={s.action} href={useHref(to)}
    onClick={(event) => onClick(event as React.MouseEvent<HTMLAnchorElement>)}>{children}</Button>;
}

/** 一个行内操作按钮：小号链接按钮；禁用时悬停说明原因。 */
export function RowActionButton({ action }: { action: RowActionDef }) {
  if (action.to !== undefined && !action.disabled) return <ActionLink to={action.to}>{action.label}</ActionLink>;
  const button = (
    <Button type="link" size="small" className={action.danger ? `${s.action} ${s.actionDanger}` : s.action} disabled={action.disabled} onClick={action.onClick}>
      {action.label}
    </Button>
  );
  if (!action.disabled || !action.disabledReason) return button;
  return (
    <Tooltip title={action.disabledReason}>
      <span className={s.disabledWrap}>{button}</span>
    </Tooltip>
  );
}

function MoreActions({ actions }: { actions: RowActionDef[] }) {
  const menuId = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const escFrameRef = useRef<number | undefined>(undefined);
  const [open, setOpen] = useState(false);

  const cancelEscFrame = () => {
    if (escFrameRef.current !== undefined) {
      window.cancelAnimationFrame(escFrameRef.current);
      escFrameRef.current = undefined;
    }
  };

  useEffect(() => cancelEscFrame, []);

  const handleOpenChange = (next: boolean) => {
    if (next) cancelEscFrame();
    setOpen(next);
  };

  const onEscape = (event: KeyboardEvent<HTMLElement>) => {
    if (!open || event.key !== "Escape" || event.nativeEvent.isComposing || event.altKey || event.ctrlKey || event.metaKey) return;
    event.preventDefault();
    event.stopPropagation();
    event.nativeEvent.stopPropagation?.();
    cancelEscFrame();
    triggerRef.current?.focus({ preventScroll: true });
    setOpen(false);
    // 兜底：若菜单同帧方向键异步移焦在退场期间把焦点拉回已关菜单内，再拉回同一行触发器；外部点击、弹窗或路由已接管焦点时不抢焦。
    escFrameRef.current = window.requestAnimationFrame(() => {
      escFrameRef.current = undefined;
      const menu = document.getElementById(menuId);
      if (menu?.contains(document.activeElement)) {
        triggerRef.current?.focus({ preventScroll: true });
      }
    });
  };

  return (
    <Dropdown
      open={open}
      onOpenChange={handleOpenChange}
      trigger={["click"]}
      menu={{
        items: actionMenuItems(actions),
        id: menuId,
        onKeyDownCapture: onEscape,
      }}
    >
      <Button
        ref={triggerRef}
        type="text"
        size="small"
        title={msg.common.more}
        aria-label={msg.common.more}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        onKeyDown={onEscape}
        icon={<Ellipsis size={16} aria-hidden />}
      />
    </Dropdown>
  );
}

/** 行内操作：最常用的在前，最多 3 个可见，其余收进“更多”（横三点）；危险操作在“更多”里的最后。 */
export function RowActions({ actions, max = 3 }: { actions: (RowActionDef | false | null | undefined)[]; max?: number }) {
  const list = actions.filter(Boolean) as RowActionDef[];
  // 只有一个操作时直接显示，不藏进只有一项的“更多”
  if (list.length === 1) return <Flex align="center" className={s.actions}><RowActionButton action={list[0]} /></Flex>;
  const safe = list.filter((a) => !a.danger);
  const danger = list.filter((a) => a.danger);
  const overflow = safe.length + danger.length > max;
  const visible = overflow ? safe.slice(0, max - 1) : safe;
  const hidden = overflow ? [...safe.slice(max - 1), ...danger] : danger;
  return (
    <Flex align="center" className={s.actions}>
      {visible.map((a) => <RowActionButton key={a.key} action={a} />)}
      {hidden.length > 0 && <MoreActions actions={hidden} />}
    </Flex>
  );
}
