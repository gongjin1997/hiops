// 卡片与布局（DESIGN.md 3.4、3.7）。页面只拼装这些积木，不写外壳和卡片的样式。
import { forwardRef, type HTMLAttributes, type ReactNode } from "react";
import s from "./card.module.css";

const cx = (...c: (string | false | null | undefined)[]) => c.filter(Boolean).join(" ");

type DivProps = HTMLAttributes<HTMLDivElement>;

/** 撑满的主卡片：占满内容区剩余高度；滚动发生在卡片内部。 */
export const PageCard = forwardRef<HTMLElement, DivProps & { fill?: boolean; clip?: boolean; as?: "section" | "div" }>(function PageCard(
  { fill = true, clip, className, as = "section", ...rest },
  ref,
) {
  const Tag = as;
  return <Tag ref={ref as never} className={cx(s.card, fill && s.fill, clip && s.clip, className)} {...rest} />;
});

/** 普通卡片（按内容高度），运维总览、侧面板。 */
export function Card({ className, fill, ...rest }: DivProps & { fill?: boolean }) {
  return <section className={cx(s.card, fill && s.fill, className)} {...rest} />;
}

/** 卡片头：标题（h2）、补充说明、右侧的链接或小号按钮。默认没有分割线。 */
export function CardHead({ title, sub, extra, line, id }: { title: ReactNode; sub?: ReactNode; extra?: ReactNode; line?: boolean; id?: string }) {
  return (
    <div className={cx(s.head, line && s.headLine)}>
      <h2 className={s.title} id={id}>{title}</h2>
      {sub && <span className={s.sub}>{sub}</span>}
      {extra && <div className={s.extra}>{extra}</div>}
    </div>
  );
}

/** 卡片体：内容卡片上下 20、左右 24；表单卡片四周 24；scroll 时填充并在内部滚动。 */
export function CardBody({ className, form, scroll, ...rest }: DivProps & { form?: boolean; scroll?: boolean }) {
  return <div className={cx(form ? s.bodyForm : s.body, scroll && s.scroll, className)} {...rest} />;
}

/** 卡片里的滚动区（表格、树、日志、表单体）。 */
export function CardScroll({ className, ...rest }: DivProps) {
  return <div className={cx(s.scroll, className)} {...rest} />;
}

/** 卡片脚：整页表单的操作行（“取消、创建”）、上一步和下一步。靠右排，主按钮在最右；永远贴着卡片底边（5.7）。 */
export function CardFoot({ className, ...rest }: DivProps) {
  return <div className={cx(s.foot, className)} {...rest} />;
}

/** 分栏卡片：左栏 272（对象面板、树、步骤树），编排器右栏 480，其余栏填充。 */
export function SplitCard({ className, ...rest }: DivProps) {
  return <section className={cx(s.card, s.fill, s.split, className)} {...rest} />;
}

export function Pane({ width = "fill", className, ...rest }: DivProps & { width?: "side" | "wide" | "fill" }) {
  return <div className={cx(s.pane, width === "side" ? s.paneSide : width === "wide" ? s.paneWide : s.paneFill, className)} {...rest} />;
}

/** 一行并排的卡片；fill 时这一行就是页面的填充元素。 */
export function Row({ fill, className, ...rest }: DivProps & { fill?: boolean }) {
  return <div className={cx(s.row, fill && s.rowFill, className)} {...rest} />;
}

/** 一列卡片（多列等高）。 */
export function Col({ className, ...rest }: DivProps) {
  return <div className={cx(s.col, className)} {...rest} />;
}

/** 纵向排列、撑满剩余高度的一组卡片。 */
export function Stack({ className, ...rest }: DivProps) {
  return <div className={cx(s.stack, className)} {...rest} />;
}
