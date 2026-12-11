// 环境切换器与环境面板（DESIGN.md 2.9、3.2、5.31）。切换后停留在同一个页面；对象详情回到所属列表。
import { useMemo, useRef, useState, type KeyboardEvent } from "react";
import { useLocation, useNavigate } from "react-router";
import { Input, Popover } from "antd";
import { Check, ChevronDown, Globe, Search } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { msg } from "@/i18n";
import { StatusTag } from "@/components/Status/Status";
import {
  ENV_CLASS_TONE, normalizeEnvClass, selectSessionEnvironment, sortEnvironments, switchEnvPath, useEnvironments, type Environment,
} from "@/lib/env";
import { findNav } from "../nav";
import p from "./envSwitcher.module.css";

const T = msg.shell;

export function EnvClassTag({ cls }: { cls: string }) {
  const c = normalizeEnvClass(cls);
  return <StatusTag tone={ENV_CLASS_TONE[c]} icon={false}>{T.envClass[c]}</StatusTag>;
}

export function EnvSwitcher({ env, platform, canManage }: { env: string | undefined; platform: boolean; canManage: boolean }) {
  const { data } = useEnvironments();
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  const [active, setActive] = useState(0);
  const listRef = useRef<HTMLDivElement>(null);
  const navigate = useNavigate();
  const location = useLocation();
  const qc = useQueryClient();
  const current = data?.find((e) => e.id === env);
  const nav = findNav(location.pathname);
  const listPath = nav?.item?.path ?? nav?.group.path ?? null;

  const list = useMemo(() => {
    const all = sortEnvironments(data ?? []);
    const kw = q.trim().toLowerCase();
    return kw ? all.filter((e) => e.name.toLowerCase().includes(kw) || e.id.toLowerCase().includes(kw)) : all;
  }, [data, q]);

  const choose = (e: Environment) => {
    setOpen(false);
    setQ("");
    if (e.id === env) return;
    void selectSessionEnvironment(e.id).catch(() => undefined);
    void qc.invalidateQueries({ queryKey: ["environments"] });
    const to = platform ? `/console/env/${encodeURIComponent(e.id)}/home` : switchEnvPath(location.pathname, location.search, e.id, listPath);
    navigate(to);
  };

  const onKeyDown = (ev: KeyboardEvent) => {
    if (ev.key === "ArrowDown") {
      ev.preventDefault();
      setActive((i) => Math.min(list.length - 1, i + 1));
    } else if (ev.key === "ArrowUp") {
      ev.preventDefault();
      setActive((i) => Math.max(0, i - 1));
    } else if (ev.key === "Enter") {
      ev.preventDefault();
      const e = list[active];
      if (e) choose(e);
    } else if (ev.key === "Escape") {
      setOpen(false);
    }
  };

  const where = nav ? (nav.item ? `${nav.group.label} › ${nav.item.label}` : nav.group.label) : "";
  const panel = (
    <div className={p.panel} onKeyDown={onKeyDown}>
      {(data?.length ?? 0) > 8 && (
        <div className={p.search}>
          <Input size="small" prefix={<Search size={14} aria-hidden />} placeholder={T.envPanel.search} value={q}
            onChange={(e) => { setQ(e.target.value); setActive(0); }} autoFocus aria-label={T.envPanel.search} />
        </div>
      )}
      <div ref={listRef} className={p.list} role="listbox" aria-label={T.envPanel.title} tabIndex={0} aria-activedescendant={list[active] ? `env-opt-${list[active].id}` : undefined}>
        {list.length === 0 && <div className={p.empty}>{data?.length ? T.envPanel.noMatch : T.envPanel.empty}</div>}
        {list.map((e, i) => {
          const isCurrent = e.id === env;
          return (
            <div
              key={e.id}
              id={`env-opt-${e.id}`}
              role="option"
              aria-selected={isCurrent}
              className={[p.row, isCurrent ? p.current : "", i === active ? p.hover : ""].join(" ")}
              onMouseEnter={() => setActive(i)}
              onClick={() => choose(e)}
            >
              <EnvClassTag cls={e.class} />
              <span className={p.name}>{e.name}</span>
              <span className={p.role}>{T.envRole[e.role] ?? e.role}</span>
              {isCurrent && <Check size={16} aria-hidden className={p.tick} />}
            </div>
          );
        })}
      </div>
      <div className={p.foot}>
        <span className={p.footText}>{platform || !where ? T.envPanel.goHome : T.envPanel.stayHere(where)}</span>
        {canManage && (
          <a className="hi-link" href="/console/admin/environments" onClick={(ev) => { ev.preventDefault(); setOpen(false); navigate("/console/admin/environments"); }}>
            {T.envPanel.manage}
          </a>
        )}
      </div>
    </div>
  );

  return (
    <Popover
      open={open}
      onOpenChange={(v) => { setOpen(v); if (v) setActive(Math.max(0, list.findIndex((e) => e.id === env))); }}
      trigger="click"
      placement="bottomRight"
      arrow={false}
      content={panel}
      styles={{ container: { padding: 0 } }}
    >
      <button
        type="button"
        className={[p.switch, open ? p.isOpen : "", platform ? p.global : ""].join(" ")}
        aria-haspopup="listbox"
        aria-expanded={open}
        title={platform ? T.header.globalHint : undefined}
        onKeyDown={(ev) => { if (ev.key === "ArrowDown" && !open) { ev.preventDefault(); setOpen(true); } }}
      >
        {platform ? (
          <>
            <Globe size={16} aria-hidden className={p.globe} />
            <span className={p.switchName}>{T.header.global}</span>
          </>
        ) : (
          <>
            {current && <EnvClassTag cls={current.class} />}
            <span className={p.switchName}>{current?.name ?? env}</span>
          </>
        )}
        <ChevronDown size={16} aria-hidden className={p.chev} />
      </button>
    </Popover>
  );
}
