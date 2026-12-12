// 布局积木（DESIGN.md 3.6）：页面用它们排版，间距只取令牌档位，不在业务代码里写像素。
import type { HTMLAttributes, ReactNode } from "react";
import { msg } from "@/i18n";
import s from "./layout.module.css";

type Gap = 2 | 4 | 8 | 12 | 16 | 20 | 24 | 32;
const G: Record<Gap, string> = { 2: s.g2, 4: s.g4, 8: s.g8, 12: s.g12, 16: s.g16, 20: s.g20, 24: s.g24, 32: s.g32 };
type DivProps = HTMLAttributes<HTMLDivElement>;
const cx = (...c: (string | false | undefined)[]) => c.filter(Boolean).join(" ");

/** 纵向排列：fill 时填满剩余高度（在其中滚动的内容自己加 scroll）。 */
export function VStack({ gap = 16, fill, scroll, pad, className, ...rest }: DivProps & { gap?: Gap; fill?: boolean; scroll?: boolean; pad?: "content" | "form" }) {
  return <div className={cx(s.v, G[gap], fill && s.fill, scroll && s.scroll, pad === "content" && s.pad, pad === "form" && s.padForm, className)} {...rest} />;
}

/** 横向排列：默认可以折行；nowrap 时不折行。 */
export function HStack({ gap = 8, nowrap, align, justify, className, ...rest }: DivProps & { gap?: Gap; nowrap?: boolean; align?: "start" | "baseline"; justify?: "between" | "end" }) {
  return (
    <div
      className={cx(s.h, G[gap], nowrap && s.nowrap, align === "start" && s.alignStart, align === "baseline" && s.alignBaseline, justify === "between" && s.between, justify === "end" && s.end, className)}
      {...rest}
    />
  );
}

/** 两列或三列的栅格（窄屏变一列）。 */
export function Grid({ cols = 2, className, ...rest }: DivProps & { cols?: 2 | 3 }) {
  return <div className={cx(cols === 2 ? s.grid2 : s.grid3, className)} {...rest} />;
}

/** 区块标题：16/24、600（卡片里的分组标题、抽屉里的分段）。 */
export function SectionTitle({ children, extra }: { children: ReactNode; extra?: ReactNode }) {
  return (
    <div className={cx(s.h, s.g12, s.nowrap)}>
      <h3 className={s.section}>{children}</h3>
      {extra && <div className={s.push}>{extra}</div>}
    </div>
  );
}

/**
 * 字段名样式的短标签（600）。必填和可选的标记与 antd 表单的全局 requiredMark 一致（DESIGN.md 5.7）：
 * required 在前面加红色星号；optional 在后面加“（可选）”；两个都不写的只用于不是输入项的小标题。
 */
export const Label = ({ children, required, optional }: { children: ReactNode; required?: boolean; optional?: boolean }) => (
  <span className={s.label}>
    {required && <span className={s.req} aria-hidden>*</span>}
    {children}
    {optional && !required && <span className="hi-form-optional">{msg.common.optional}</span>}
  </span>
);

/** 不走 antd Form 的表单项：标签（必填带星号）、控件、错误说明。提交时缺项就在这里写出来，不再静默不提交。 */
export function Field({ label, required, optional, error, children }: { label: ReactNode; required?: boolean; optional?: boolean; error?: ReactNode; children: ReactNode }) {
  return (
    <div className={s.field}>
      <Label required={required} optional={optional}>{label}</Label>
      {children}
      {error && <span className={s.fieldError} role="alert">{error}</span>}
    </div>
  );
}
/** 辅助说明（12/20 辅助色）。 */
export const Sub = ({ children }: { children: ReactNode }) => <span className={s.sub}>{children}</span>;
/** 把后面的元素推到右侧。 */
export const Push = ({ children }: { children?: ReactNode }) => <div className={s.push}>{children}</div>;
