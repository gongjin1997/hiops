// 搜索面板（DESIGN.md 5.31、2.10 第 5 条）：按名称和别名（含重构前的菜单名）匹配页面；空输入显示最近访问和常用页面。
import { Fragment, useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { useNavigate } from "react-router";
import { Modal } from "antd";
import { CornerDownLeft, History, Search } from "lucide-react";
import { msg } from "@/i18n";
import { Time } from "@/components/Display/Display";
import { readPref, writePref } from "@/lib/prefs";
import { Kbd } from "@/components/IconButton/IconButton";
import { findNav, navHref, type NavGroup, type NavLeaf } from "../nav";
import s from "./searchPalette.module.css";

const T = msg.shell.searchPanel;

export interface SearchablePage {
  group: NavGroup;
  item: NavLeaf | null;
  label: string;
  aliases: string[];
}

export interface RecentVisit {
  path: string;
  label: string;
  at: number;
  owner: string;
  env: string;
}

const RECENT_KEY = "recentVisits";

function historyFor(owner: string, env: string) {
  const rows = readPref<RecentVisit[]>(RECENT_KEY, []);
  return Array.isArray(rows) ? rows.filter(r => r?.owner === owner && r.env === env &&
    typeof r.label === "string" && typeof r.path === "string" && Number.isFinite(r.at)) : [];
}

export function recordVisit(v: Omit<RecentVisit, "at">): void {
  const rows = readPref<RecentVisit[]>(RECENT_KEY, []);
  const prior = Array.isArray(rows) ? rows.filter(r => r?.owner === v.owner && r.path !== v.path) : [];
  writePref(RECENT_KEY, [{ ...v, at: Date.now() }, ...prior].slice(0, 40));
}

export function recentPages(owner: string, env: string | undefined, pages: SearchablePage[]) {
  return historyFor(owner, env ?? "").filter(r => {
    const path = r.path.split(/[?#]/)[0];
    const current = findNav(path);
    if (!current || /[\\]|(?:^|\/)\.{1,2}(?:\/|$)/.test(path)) return false;
    if (current.group.scope === "env" && (!env || !path.startsWith("/console/env/" + encodeURIComponent(env) + "/"))) return false;
    return pages.some(p => p.group.key === current.group.key && p.item?.key === current.item?.key);
  }).slice(0, 5);
}

function highlight(text: string, q: string): ReactNode {
  if (!q) return text;
  const i = text.toLowerCase().indexOf(q.toLowerCase());
  if (i < 0) return text;
  return (
    <>
      {text.slice(0, i)}
      <b>{text.slice(i, i + q.length)}</b>
      {text.slice(i + q.length)}
    </>
  );
}

interface Row {
  key: string;
  to: string;
  label: ReactNode;
  sub?: ReactNode;
  trail?: ReactNode;
  icon?: ReactNode;
}

export function SearchPalette({ open, onClose, pages, env, owner }: { owner: string; open: boolean; onClose: () => void; pages: SearchablePage[]; env: string | undefined }) {
  const [q, setQ] = useState("");
  const [active, setActive] = useState(0);
  const navigate = useNavigate();
  const inputRef = useRef<HTMLInputElement>(null);
  const composing = useRef(false);

  useEffect(() => {
    if (open) {
      setQ("");
      setActive(0);
    }
  }, [open]);

  const sections = useMemo(() => {
    const kw = q.trim();
    const out: { title: string; rows: Row[] }[] = [];
    const pageRow = (p: SearchablePage, alias?: string): Row => ({
      key: `page:${p.item?.key ?? p.group.key}`,
      to: navHref(p.group, p.item, env),
      label: highlight(p.item ? p.label : p.group.label, kw),
      sub: alias ? T.oldName(alias) : p.item ? p.group.label : undefined,
    });
    if (!kw) {
      const recent = recentPages(owner, env, pages);
      if (recent.length) {
        out.push({
          title: T.recent,
          rows: recent.map((r) => ({ key: `recent:${r.path}`, to: r.path, label: r.label, trail: <Time value={r.at} relative />, icon: <History size={16} aria-hidden /> })),
        });
      }
      out.push({ title: T.common, rows: pages.slice(0, 6).map((p) => pageRow(p)) });
      return out;
    }
    const lower = kw.toLowerCase();
    const rows: Row[] = [];
    for (const p of pages) {
      const name = p.item ? p.label : p.group.label;
      if (name.toLowerCase().includes(lower) || p.group.label.toLowerCase().includes(lower)) {
        rows.push(pageRow(p));
        continue;
      }
      const alias = p.aliases.find((a) => a.toLowerCase().includes(lower));
      if (alias) rows.push({ ...pageRow(p, `${p.group.label} › ${alias}`), sub: <>{T.oldName("")}{highlight(`${p.group.label} › ${alias}`, kw)}</> });
    }
    if (rows.length) out.push({ title: T.pages, rows });
    return out;
  }, [q, pages, env, owner]);

  const flat = sections.flatMap((sec) => sec.rows);

  const go = (row: Row | undefined) => {
    if (!row) return;
    onClose();
    navigate(row.to);
  };

  const onKeyDown = (e: KeyboardEvent) => {
    if (composing.current) return;
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setActive((i) => Math.min(flat.length - 1, i + 1));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setActive((i) => Math.max(0, i - 1));
    } else if (e.key === "Enter") {
      e.preventDefault();
      go(flat[active]);
    }
  };

  let index = -1;
  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={null}
      closable={false}
      width={640}
      style={{ top: 96 }}
      destroyOnHidden
      afterOpenChange={(v) => v && inputRef.current?.focus()}
      styles={{
        container: { padding: 0, borderRadius: "var(--hi-radius-xl)", overflow: "hidden", boxShadow: "var(--hi-shadow-modal)" },
        body: { padding: 0 },
      }}
      aria-label={msg.shell.header.search}
    >
      <div className={s.inputRow}>
        <Search size={20} aria-hidden className={s.searchIcon} />
        <input
          ref={inputRef}
          className={s.input}
          value={q}
          placeholder={T.placeholder}
          aria-label={T.placeholder}
          role="combobox"
          aria-expanded
          aria-controls="hi-search-results"
          aria-activedescendant={flat[active] ? `hi-sr-${active}` : undefined}
          onChange={(e) => { setQ(e.target.value); setActive(0); }}
          onCompositionStart={() => { composing.current = true; }}
          onCompositionEnd={() => { composing.current = false; }}
          onKeyDown={onKeyDown}
        />
        <Kbd>{T.esc}</Kbd>
      </div>
      <div className={s.results} id="hi-search-results" role="listbox">
        {flat.length === 0 && q.trim() && (
          <div className={s.noResult}>
            <div className={s.noResultTitle}>{T.noResult(q.trim())}</div>
            <div className={s.noResultHint}>{T.noResultHint}</div>
          </div>
        )}
        {sections.map((sec) => (
          <Fragment key={sec.title}>
            <div className={s.groupTitle}>{sec.title}</div>
            {sec.rows.map((r) => {
              index += 1;
              const i = index;
              return (
                <div
                  key={r.key}
                  id={`hi-sr-${i}`}
                  role="option"
                  aria-selected={i === active}
                  className={[s.row, i === active ? s.rowActive : ""].join(" ")}
                  onMouseEnter={() => setActive(i)}
                  onClick={() => go(r)}
                >
                  {r.icon}
                  <div className={s.rowBody}>
                    <div className={s.rowLabel}>{r.label}</div>
                    {r.sub && <div className={s.rowSub}>{r.sub}</div>}
                  </div>
                  {r.trail && <span className={s.rowTrail}>{r.trail}</span>}
                  {i === active && <CornerDownLeft size={16} aria-hidden className={s.enter} />}
                </div>
              );
            })}
          </Fragment>
        ))}
      </div>
      <div className={s.foot}>
        <span>{T.hintSelect}</span>
        <span>{T.hintOpen}</span>
        <span>{T.hintClose}</span>
        <span className={s.footRight}>{T.hintOld}</span>
      </div>
    </Modal>
  );
}
