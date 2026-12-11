// 页签（DESIGN.md 5.11）：同一对象的几个侧面，或同一集合的几个类别；不超过 6 个，不嵌套。选中的页签写进地址路径。
import { useRef, type KeyboardEvent, type ReactNode } from "react";
import { Link, useNavigate } from "react-router";
import s from "./tabs.module.css";

export interface TabItem {
  key: string;
  label: ReactNode;
  to: string;
  count?: number;
}

export function CardTabs({ items, active, extra, label }: { items: TabItem[]; active: string; extra?: ReactNode; label: string }) {
  const navigate = useNavigate();
  const refs = useRef<(HTMLAnchorElement | null)[]>([]);
  const onKeyDown = (e: KeyboardEvent, i: number) => {
    const dir = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
    if (!dir) return;
    e.preventDefault();
    const next = (i + dir + items.length) % items.length;
    refs.current[next]?.focus();
    const it = items[next];
    if (it) navigate(it.to, { replace: true });
  };
  return (
    <div className={s.tabs}>
      <div role="tablist" aria-label={label} style={{ display: "contents" }}>
        {items.map((it, i) => (
          <Link
            key={it.key}
            ref={(el) => { refs.current[i] = el; }}
            to={it.to}
            replace
            role="tab"
            aria-selected={it.key === active}
            tabIndex={it.key === active ? 0 : -1}
            className={[s.tab, it.key === active ? s.on : ""].join(" ")}
            onKeyDown={(e) => onKeyDown(e, i)}
          >
            {it.label}
            {it.count !== undefined && <span className={s.count}>{it.count}</span>}
          </Link>
        ))}
      </div>
      {extra && <div className={s.extra}>{extra}</div>}
    </div>
  );
}

/** 不改地址的页签（抽屉、面板里的局部切换）。 */
export function LocalTabs({ items, active, onChange, extra, label }: { items: { key: string; label: ReactNode; count?: number }[]; active: string; onChange: (k: string) => void; extra?: ReactNode; label: string }) {
  return (
    <div className={s.tabs}>
      <div role="tablist" aria-label={label} style={{ display: "contents" }}>
        {items.map((it) => (
          <button key={it.key} type="button" role="tab" aria-selected={it.key === active} className={[s.tab, it.key === active ? s.on : ""].join(" ")} onClick={() => onChange(it.key)}>
            {it.label}
            {it.count !== undefined && <span className={s.count}>{it.count}</span>}
          </button>
        ))}
      </div>
      {extra && <div className={s.extra}>{extra}</div>}
    </div>
  );
}
