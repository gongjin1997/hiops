// 卡片与页面布局（DESIGN.md 3.4）。页面不写标题：位置由页头的面包屑说明；卡片只在一页有多块内容时写分区标题。
// 内容区（AppShell 的 main）本身就是一列：每页放一张或几张 Panel，最后一张默认填满剩余高度。
import { createContext, useId, useState, type ReactNode, type Ref } from "react";
import { useNavigate } from "react-router";
import { Card, Flex, Splitter, Tabs, Typography } from "antd";
import { ChevronDown, ChevronUp } from "lucide-react";
import { usePhone } from "@/lib/compat/useMedia";
import { SmallSize } from "./SmallSize";
import s from "./layout.module.css";

const cx = (...c: (string | false | null | undefined)[]) => c.filter(Boolean).join(" ") || undefined;

export interface PanelTab {
  key: string;
  label: ReactNode;
  /** 计数徽标：数量为 0 时不显示 */
  count?: number;
  disabled?: boolean;
  /** 写进地址的页签：切换时替换当前地址（不新增历史记录），刷新和分享都能回到这一页签 */
  to?: string;
}

export interface PanelProps {
  /** 分区标题：页面只有一张卡片时不写 */
  title?: ReactNode;
  /** 标题后的补充说明（辅助色、小一号） */
  subtitle?: ReactNode;
  /** 卡片头右侧：链接或按钮（自动是小号，5.1） */
  extra?: ReactNode;
  /** 卡片头的页签（组件库 Card 的 tabList）。页签写了 to 而没写 onChange 时，切换就是换地址 */
  tabs?: { items: PanelTab[]; active: string; onChange?: (key: string) => void; extra?: ReactNode };
  /** 页脚：贴在卡片底边的操作行，按钮靠右，主操作在最右 */
  footer?: ReactNode;
  /** 页脚左侧的一句状态（如“有未保存的修改”）；只在有页脚时显示 */
  status?: ReactNode;
  /** fill：填满剩余高度、内容在卡片里滚动（默认）；auto：高度随内容；
   *  fit：高度随内容，但空间不够时让出高度、内容在卡片里滚动，保证下面填满的卡片不小于最小高度（运维总览的“待我处理”） */
  height?: "fill" | "auto" | "fit";
  /** 并排时的宽度：side 320、wide 480；不写则平分剩余宽度 */
  width?: "side" | "wide";
  /** none：内容自带内边距（表格、分栏、列表、编辑器） */
  padding?: "default" | "none";
  /** plain：没有外框和圆角，用在分栏卡片的栏里、抽屉里 */
  variant?: "card" | "plain";
  loading?: boolean;
  className?: string;
  id?: string;
  "aria-label"?: string;
  /** 详情抽屉关闭后要把焦点还给卡片里的触发元素时，用 ref 和 tabIndex={-1} 把卡片当作焦点容器 */
  ref?: Ref<HTMLDivElement>;
  tabIndex?: number;
  children?: ReactNode;
}

/** 页签项（带计数徽标）：卡片头的页签和单独用的组件库 Tabs 都用它，计数的样子一致。 */
export const tabItems = (items: PanelTab[]) => items.map((t) => ({ key: t.key, label: tabLabel(t), disabled: t.disabled }));

/** 页签计数：0 也显示（说明已经查过、确实没有）；超过 999 显示 999+。 */
const tabLabel = (t: PanelTab) =>
  t.count !== undefined ? (
    <Flex align="center" gap={6}>
      {t.label}
      <span className={s.tabCount}>{t.count > 999 ? "999+" : t.count}</span>
    </Flex>
  ) : t.label;

export function Panel(props: PanelProps) {
  const { tabs } = props;
  if (tabs && !tabs.onChange && tabs.items.some((t) => t.to)) return <RoutedPanel {...props} />;
  return <PanelView {...props} />;
}

/** 页签写进地址的卡片：切换页签时替换当前地址。 */
function RoutedPanel({ tabs, ...rest }: PanelProps) {
  const navigate = useNavigate();
  const items = tabs?.items ?? [];
  const onChange = (key: string) => {
    const tab = items.find((t) => t.key === key);
    if (tab?.to) navigate(tab.to, { replace: true });
  };
  return <PanelView {...rest} tabs={tabs && { ...tabs, onChange }} />;
}

/** 供同层底座组件（如 DataTable）感知外层 Panel 是否按内容高度展开，避免在 height="auto" 卡片内被 flex-basis: 0 压成 0px。 */
export const PanelHeightContext = createContext<PanelProps["height"]>(undefined);

function PanelView({ title, subtitle, extra, tabs, footer, status, height = "fill", width, padding = "default", variant = "card", loading, className, children, ...rest }: PanelProps) {
  const head = title && subtitle ? (
    <Flex align="baseline" gap={12} style={{ minWidth: 0 }}>
      <span>{title}</span>
      <Typography.Text type="secondary" ellipsis className={s.subtitle}>{subtitle}</Typography.Text>
    </Flex>
  ) : title;
  const flush = padding === "none";
  return (
    <Card
      {...rest}
      role={rest["aria-label"] ? "region" : undefined}
      title={head}
      extra={extra && <SmallSize>{extra}</SmallSize>}
      tabList={tabs && tabItems(tabs.items)}
      activeTabKey={tabs?.active}
      onTabChange={tabs?.onChange}
      tabBarExtraContent={tabs?.extra && <SmallSize>{tabs.extra}</SmallSize>}
      loading={loading}
      variant={variant === "plain" ? "borderless" : "outlined"}
      className={cx(s.panel, variant === "plain" && s.plain, s[height], width === "side" && s.side, width === "wide" && s.wide, className)}
      classNames={{ header: s.head, body: cx(s.body, !!footer && s.withFooter) }}
      styles={{ body: flush || footer ? { padding: 0 } : undefined }}
    >
      <PanelHeightContext.Provider value={height}>
        {footer ? (
          <>
            <div className={cx(s.content, flush && s.flushContent)}>{children}</div>
            <div className={s.footer}>
              {status && <Typography.Text type="secondary" className={s.footerStatus}>{status}</Typography.Text>}
              {footer}
            </div>
          </>
        ) : children}
      </PanelHeightContext.Provider>
    </Card>
  );
}

/** 一行并排的卡片，等高；默认这一行填满剩余高度。 */
export function PanelRow({ children, height = "fill" }: { children: ReactNode; height?: "fill" | "auto" }) {
  return <Flex gap={16} className={cx(s.row, height === "auto" && s.auto)}>{children}</Flex>;
}

/** 并排的一列卡片（运维总览的左右两列等）：上下排，最后一张填满这一列。
 *  width 同 Panel（固定宽度）；不写时按 grow 分剩余宽度（默认 1，两列 3 和 2 就是 3:2）。 */
export function PanelColumn({ children, width, grow }: { children: ReactNode; width?: "side" | "wide"; grow?: number }) {
  return (
    <Flex vertical gap={16} className={cx(s.column, width === "side" && s.side, width === "wide" && s.wide)} style={grow && !width ? { flexGrow: grow } : undefined}>
      {children}
    </Flex>
  );
}

export interface SplitPanelProps extends Omit<PanelProps, "padding" | "children"> {
  /** 侧栏内容：对象列表、目录树、步骤树 */
  side: ReactNode;
  /** 侧栏在左（默认）还是在右 */
  sidePosition?: "start" | "end";
  /** 手机上侧栏是筛选用的目录树这类（不是对象摘要）时写：侧栏默认收起成一行“{phoneSideLabel} ▾”，点开再看（3.6）。
   *  侧栏是 SideList 的不用写，SideList 在手机上自己会收成选择器 */
  phoneSideLabel?: string;
  children: ReactNode;
}

/** 手机上收起的侧栏：一行按钮，点开在原地展开，最高半屏。 */
function CollapsedSide({ label, end, children }: { label: string; end: boolean; children: ReactNode }) {
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <div className={cx(s.stackSide, s.sidePane, s.stackCollapsible, end && s.stackEnd)} data-split-pane="side">
      <button type="button" className={s.sideToggle} aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)}>
        <span>{label}</span>
        {open ? <ChevronUp size={16} aria-hidden /> : <ChevronDown size={16} aria-hidden />}
      </button>
      <div id={id} hidden={!open} className={s.sideBody}>{children}</div>
    </div>
  );
}

/** 一张卡片里左右分栏（主从布局）：栏间是可拖动的分隔线，每栏各自滚动。 */
export function SplitPanel({ side, sidePosition = "start", phoneSideLabel, children, ...panel }: SplitPanelProps) {
  const phone = usePhone();
  // 手机上放不下两栏（主栏至少 320）：改成上下排，侧栏在前、最高半屏，没有拖动线（3.6）
  if (phone) {
    const sideBox = phoneSideLabel
      ? <CollapsedSide key="side" label={phoneSideLabel} end={sidePosition === "end"}>{side}</CollapsedSide>
      : <div key="side" className={cx(s.stackSide, s.sidePane, sidePosition === "end" && s.stackEnd)} data-split-pane="side">{side}</div>;
    const mainBox = <div key="main" className={s.stackMain} data-split-pane="main">{children}</div>;
    return (
      <Panel {...panel} padding="none">
        <div className={s.stack}>{sidePosition === "start" ? [sideBox, mainBox] : [mainBox, sideBox]}</div>
      </Panel>
    );
  }
  const sidePane = (
    <Splitter.Panel key="side" defaultSize={280} min={200} max="60%" className={cx(s.pane, s.sidePane)}>
      {side}
    </Splitter.Panel>
  );
  const mainPane = (
    <Splitter.Panel key="main" min={320} className={s.pane}>
      {children}
    </Splitter.Panel>
  );
  return (
    <Panel {...panel} padding="none">
      <Splitter className={s.split}>{sidePosition === "start" ? [sidePane, mainPane] : [mainPane, sidePane]}</Splitter>
    </Panel>
  );
}

/** 卡片正文里的二级页签（组件库 Tabs，小号）：左右与卡片内容对齐，下方一条分隔线。一级页签放卡片头（Panel 的 tabs）。 */
export function SubTabs({ items, active, onChange, extra, "aria-label": ariaLabel }: {
  items: PanelTab[];
  active: string;
  onChange: (key: string) => void;
  extra?: ReactNode;
  "aria-label"?: string;
}) {
  return (
    <Tabs
      className={s.subTabs}
      size="small"
      activeKey={active}
      onChange={onChange}
      items={tabItems(items)}
      tabBarExtraContent={extra}
      aria-label={ariaLabel}
    />
  );
}

/**
 * 栏里的一段内容（分栏卡片的右栏、页签卡片的内容区）：左右 24、上下 20，里面竖排、间距 16，手机上内边距 16（DESIGN.md 3.4）。
 * 高度随内容：后面接的 bare 表格、编辑器或日志填满余下的高度。页面不再各自写一份带内边距的 div。
 */
export function PaneSection({ children }: { children: ReactNode }) {
  return <div className={s.paneSection}>{children}</div>;
}

/**
 * 栏里填满余下高度的一块：接在 PaneSection 后面，放编辑器、预览、日志（它们写 fill），左右下与 PaneSection 对齐（DESIGN.md 3.4）。
 * 视口太矮或手机上不再填满，按里面控件的最小高度显示，整栏滚动。表格不用它，用 bare 表格。
 */
export function PaneFill({ children }: { children: ReactNode }) {
  return <div className={s.paneFill}>{children}</div>;
}

/**
 * 执行详情的右栏（P7）：上面一段（PaneSection：进度、所选目标的信息、提示），下面的日志撑满余下的高度，
 * 中间一条分隔线。放在 padding="none" 的 Panel 里；日志自带工具条和内边距，左右贴边（DESIGN.md 3.4、6）。
 */
export function LogPane({ children }: { children: ReactNode }) {
  return <div className={s.logPane}>{children}</div>;
}

/**
 * 卡片里的分组标题（16/24、600）。右侧的操作由底座排成一组（间距 8）并给小号（DESIGN.md 5.1），
 * 页面直接传几个按钮或开关，不用再包一层排间距，也不写 size。
 */
export function SectionTitle({ children, extra, level = 5, id }: { children: ReactNode; extra?: ReactNode; level?: 4 | 5; id?: string }) {
  return (
    <Flex align="center" justify="space-between" gap={12} wrap>
      <Typography.Title level={level} id={id} style={{ margin: 0 }}>{children}</Typography.Title>
      {extra && <SmallSize><Flex align="center" gap={8} wrap>{extra}</Flex></SmallSize>}
    </Flex>
  );
}
