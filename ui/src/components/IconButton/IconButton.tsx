// 图标按钮、行内操作、链接按钮、快捷键提示（DESIGN.md 5.1、5.8）。纯图标按钮必须有 aria-label 和悬停提示，两者文字相同。
import { forwardRef, type ButtonHTMLAttributes, type ReactNode } from "react";
import { Tooltip } from "antd";
import s from "./iconButton.module.css";

type BtnProps = Omit<ButtonHTMLAttributes<HTMLButtonElement>, "children"> & {
  label: string;
  icon: ReactNode;
  /** 放在页头的画布上（悬停底色不同） */
  canvas?: boolean;
  size?: "sm" | "md";
  active?: boolean;
  /** 禁用时的原因，悬停显示 */
  disabledReason?: string;
};

export const IconButton = forwardRef<HTMLButtonElement, BtnProps>(function IconButton(
  { label, icon, canvas, size = "md", active, disabledReason, className, disabled, type = "button", ...rest },
  ref,
) {
  const btn = (
    <button
      ref={ref}
      type={type}
      aria-label={label}
      disabled={disabled}
      className={[s.btn, canvas ? s.canvas : "", size === "sm" ? s.sm : "", active ? s.active : "", className ?? ""].join(" ")}
      {...rest}
    >
      {icon}
    </button>
  );
  return (
    <Tooltip title={disabled && disabledReason ? disabledReason : label} mouseEnterDelay={0.3}>
      {disabled ? <span>{btn}</span> : btn}
    </Tooltip>
  );
});

type ActProps = ButtonHTMLAttributes<HTMLButtonElement> & { danger?: boolean; disabledReason?: string };

/** 表格行内操作：最多 3 个可见，其余收进“更多”；因状态不可用时禁用并说明原因。 */
export function RowAction({ danger, disabledReason, className, disabled, type = "button", ...rest }: ActProps) {
  const btn = <button type={type} disabled={disabled} className={[s.rowAct, danger ? s.danger : "", className ?? ""].join(" ")} {...rest} />;
  if (disabled && disabledReason) {
    return (
      <Tooltip title={disabledReason}>
        <span>{btn}</span>
      </Tooltip>
    );
  }
  return btn;
}

/** 链接按钮：卡片头的“查看全部”、“重置”等。 */
export function LinkButton({ className, type = "button", ...rest }: ButtonHTMLAttributes<HTMLButtonElement>) {
  return <button type={type} className={[s.link, className ?? ""].join(" ")} {...rest} />;
}

export function Kbd({ children }: { children: ReactNode }) {
  return <kbd className={s.kbd}>{children}</kbd>;
}
