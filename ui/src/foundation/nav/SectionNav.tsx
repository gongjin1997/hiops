// 分区导航（DESIGN.md 5.9）：一个对象的分区超过 6 个、或需要分组时，用主从卡片左栏的竖排导航（组件库 Menu）。
// 选中的分区写进地址路径；项右侧可带计数和状态点（状态点的文字给读屏和悬停提示）。
// 手机上（3.6）竖排导航会占掉大半屏，改成横向滚动的一行，选中项滚进可见范围；组之间用竖线隔开。
import { Fragment, useLayoutEffect, useRef, type ReactNode } from "react";
import { Link } from "react-router";
import { Badge, Flex, Menu, Tooltip, type MenuProps } from "antd";
import type { Tone } from "@/lib/status";
import { usePhone } from "@/lib/compat/useMedia";
import s from "./sectionNav.module.css";

export interface SectionNavItem {
  key: string;
  label: ReactNode;
  to: string;
  count?: number;
  /** 分区的状态（如集成配置的“未配置 / 已配置并测试通过”） */
  status?: { tone: Tone; label: string };
}

const BADGE = { neutral: "default", success: "success", warning: "warning", error: "error", processing: "processing" } as const;

function itemLabel(it: SectionNavItem, active: boolean) {
  return (
    <Link to={it.to} className={s.link} aria-current={active ? "page" : undefined}>
      <Flex align="center" gap={8}>
        <span className={s.text}>{it.label}</span>
        {it.count !== undefined && <span className={s.count}>{it.count}</span>}
        {it.status && (
          <Tooltip title={it.status.label}>
            <Badge status={BADGE[it.status.tone]} aria-label={it.status.label} />
          </Tooltip>
        )}
      </Flex>
    </Link>
  );
}

function SectionStrip({ groups, active, label }: { groups: { title?: ReactNode; items: SectionNavItem[] }[]; active: string; label: string }) {
  const ref = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    const strip = ref.current;
    const on = strip?.querySelector<HTMLElement>('[aria-current="page"]');
    if (!strip || !on) return;
    // 只横向滚动这一行，不用 scrollIntoView（它会连带滚动整个内容区）
    strip.scrollLeft = Math.max(0, on.offsetLeft - (strip.clientWidth - on.offsetWidth) / 2);
  }, [active]);
  return (
    <nav ref={ref} aria-label={label} className={s.strip}>
      {groups.filter((g) => g.items.length > 0).map((g, gi) => (
        <Fragment key={gi}>
          {gi > 0 && <span className={s.sep} aria-hidden />}
          {g.items.map((it) => (
            <Link key={it.key} to={it.to} className={`${s.chip}${it.key === active ? ` ${s.on}` : ""}`} aria-current={it.key === active ? "page" : undefined}>
              {it.label}
              {it.count !== undefined && <span className={s.count}>{it.count}</span>}
              {it.status && <Badge status={BADGE[it.status.tone]} aria-label={it.status.label} />}
            </Link>
          ))}
        </Fragment>
      ))}
    </nav>
  );
}

export function SectionNav({ groups, active, label }: { groups: { title?: ReactNode; items: SectionNavItem[] }[]; active: string; label: string }) {
  const phone = usePhone();
  if (phone) return <SectionStrip groups={groups} active={active} label={label} />;
  const items: NonNullable<MenuProps["items"]> = [];
  groups.forEach((g, gi) => {
    const children = g.items.map((it) => ({ key: it.key, label: itemLabel(it, it.key === active) }));
    if (g.title) items.push({ type: "group", key: `g${gi}`, label: g.title, children });
    else items.push(...children);
  });
  return (
    <nav aria-label={label} className={s.nav}>
      <Menu mode="inline" inlineIndent={12} selectedKeys={[active]} items={items} className={s.menu} classNames={{ itemTitle: s.title }} />
    </nav>
  );
}
