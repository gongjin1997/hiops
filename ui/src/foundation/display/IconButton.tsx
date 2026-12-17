// 图标按钮（DESIGN.md 5.1）：组件库 Button（type="text"）加悬停提示。纯图标按钮必须有 aria-label 和提示，两者文字相同。
// 尺寸：默认 32 方形；small（24）只用在表格行内和紧凑的列表项里。
import type { ReactNode, Ref } from "react";
import { Button, Tooltip, type ButtonProps } from "antd";

export interface IconButtonProps extends Omit<ButtonProps, "children" | "type" | "icon" | "size" | "title"> {
  /** 提示文字，同时是 aria-label */
  label: string;
  icon: ReactNode;
  size?: "small" | "middle";
  /** 切换类按钮的选中态 */
  active?: boolean;
  /** 禁用时的原因，悬停显示 */
  disabledReason?: string;
  ref?: Ref<HTMLButtonElement>;
}

export function IconButton({ label, icon, size, active, disabledReason, disabled, ...rest }: IconButtonProps) {
  const button = (
    <Button
      {...rest}
      type="text"
      size={size}
      icon={icon}
      aria-label={label}
      aria-pressed={active === undefined ? undefined : active}
      variant={active ? "filled" : undefined}
      color={active ? "default" : undefined}
      disabled={disabled}
    />
  );
  return (
    <Tooltip title={disabled && disabledReason ? disabledReason : label} mouseEnterDelay={0.3}>
      {disabled ? <span style={{ display: "inline-flex", cursor: "not-allowed" }}>{button}</span> : button}
    </Tooltip>
  );
}
