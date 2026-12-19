// 环境切换器与环境面板（DESIGN.md 2.9、3.2、5.20）。切换后停留在同一个页面；对象详情回到所属列表。
import { createContext, useContext, useEffect, useId, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { useLocation, useNavigate } from "react-router";
import { App, Input, Popover, type InputRef } from "antd";
import { Check, ChevronDown, Globe, Search } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { msg } from "@/i18n";
import {
  ENV_CLASS_TONE, envKeys, normalizeEnvClass, selectSessionEnvironment, sortEnvironments, switchEnvPath, useEnvironments, type Environment,
} from "@/lib/env";
import { enc } from "@/lib/request/client";
import { labelOf } from "@/lib/status";
import { findNav } from "../nav";
import p from "./envSwitcher.module.css";
import { StatusTag } from "@/foundation";

const T = msg.shell;
export const FilesTarget = createContext<string | undefined>(undefined);
export const MemberTarget = createContext<string | undefined>(undefined);

/** 环境类型标签：只标生产、预发布、开发；“自定义”不带信息，不显示（2026-12-12 改）。 */
export function EnvClassTag({ cls }: { cls: string }) {
  const c = normalizeEnvClass(cls);
  if (c === "custom") return null;
  return <StatusTag tone={ENV_CLASS_TONE[c]} icon={false}>{T.envClass[c]}</StatusTag>;
}

export function EnvSwitcher({ env, platform, canManage, stayWhere, onOpen }: { env: string | undefined; platform: boolean; canManage: boolean; stayWhere?: string; onOpen?: () => void }) {
  const target = useContext(MemberTarget);
  const files = useContext(FilesTarget);
  const environments = useEnvironments();
  const data = environments.isSuccess ? environments.data : undefined;
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  const [active, setActive] = useState(0);
  const listId = useId();
  const trigger = useRef<HTMLButtonElement>(null);
  const search = useRef<InputRef>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const navigate = useNavigate();
  const location = useLocation();
  const qc = useQueryClient();
  const { message } = App.useApp();
  const current = data?.find((e) => e.id === env);
  const nav = findNav(location.pathname);
  const listPath = nav?.item?.path ?? nav?.group.path ?? null;

  const all = useMemo(() => sortEnvironments(data ?? []), [data]);
  const list = useMemo(() => {
    const kw = q.trim().toLowerCase();
    return kw ? all.filter((e) => e.name.toLowerCase().includes(kw) || e.id.toLowerCase().includes(kw)) : all;
  }, [all, q]);

  function changeOpen(next: boolean) {
    setOpen(next);
    setQ("");
    if (next) {
      setActive(Math.max(0, all.findIndex((e) => e.id === env)));
      onOpen?.();
    }
  }

  useEffect(() => {
    const box = listRef.current;
    if (open && box && box.scrollHeight > box.clientHeight) {
      box.querySelectorAll<HTMLElement>('[role="option"]')[active]?.scrollIntoView({ block: "nearest" });
    }
  }, [active, list, open]);

  function dismiss() {
    changeOpen(false);
    trigger.current?.focus({ preventScroll: true });
  }

  const choose = (e: Environment) => {
    dismiss();
    if (e.id === env) return;
    // 记住“上次使用的环境”失败不影响切换（地址里已经带了环境），但要让人知道
    void selectSessionEnvironment(e.id).catch(() => void message.warning(T.envPanel.rememberFailed));
    void qc.invalidateQueries({ queryKey: envKeys.list });
    const to = platform ? `/console/env/${encodeURIComponent(e.id)}/home` : switchEnvPath(location.pathname, location.search, e.id, listPath);
    navigate(to);
  };

  const onKeyDown = (ev: KeyboardEvent) => {
    if (ev.nativeEvent.isComposing || (ev.target instanceof Element && ev.target.closest("a") && ev.key !== "Escape")) return;
    if (ev.key === "ArrowDown") {
      ev.preventDefault();
      setActive((i) => Math.max(0, Math.min(list.length - 1, i + 1)));
    } else if (ev.key === "ArrowUp") {
      ev.preventDefault();
      setActive((i) => Math.max(0, i - 1));
    } else if (ev.key === "Enter") {
      ev.preventDefault();
      const e = list[active];
      if (e) choose(e);
    } else if (ev.key === "Escape") {
      ev.preventDefault();
      ev.stopPropagation();
      dismiss();
    }
  };

  const activeId = list[active] ? `env-opt-${list[active].id}` : undefined;
  const where = stayWhere ?? (nav ? (nav.item ? `${nav.group.label} › ${nav.item.label}` : nav.group.label) : "");
  const panel = (
    <div className={p.panel} onKeyDown={onKeyDown}>
      {(data?.length ?? 0) > 8 && (
        <div className={p.search}>
          <Input ref={search} size="small" prefix={<Search size={14} aria-hidden />} placeholder={T.envPanel.search} value={q}
            role="combobox" aria-expanded={open} aria-controls={listId} aria-activedescendant={activeId}
            onChange={(e) => { setQ(e.target.value); setActive(0); }} aria-label={T.envPanel.search} />
        </div>
      )}
      <div ref={listRef} id={listId} className={p.list} role="listbox" aria-label={T.envPanel.title} tabIndex={0} aria-activedescendant={activeId}>
        {list.length === 0 && <div className={p.empty}>{data?.length ? T.envPanel.noMatch : T.envPanel.empty}</div>}
        {data?.length === 1 && !q && (
          <div className={p.only}>
            {T.envPanel.onlyOne}
            {canManage && (
              <a className="hi-link" href="/console/admin/environments?create=1" onClick={(ev) => { ev.preventDefault(); setOpen(false); navigate("/console/admin/environments?create=1"); }}>
                {T.envPanel.create}
              </a>
            )}
          </div>
        )}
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
              <span className={p.role}>{labelOf(T.envRole, e.role, "shell.envRole")}</span>
              {isCurrent && <Check size={16} aria-hidden className={p.tick} />}
            </div>
          );
        })}
      </div>
      <div className={p.foot}>
        <span className={p.footText}>{platform || !where ? T.envPanel.goHome : T.envPanel.stayHere(where)}</span>
        {!platform && current && files === current.id && !canManage && (
          <a className="hi-link" href={`/console/admin/environments/${enc(files)}/files`} onClick={ev => {
            ev.preventDefault();
            dismiss();
            navigate(`/console/admin/environments/${enc(files)}/files`);
          }}>{msg.admin.env.sections.files}</a>
        )}
        {!platform && current && target === current.id && !canManage && (
          <a className="hi-link" href={`/console/admin/environments/${enc(target)}/members`} onClick={ev => {
            ev.preventDefault();
            dismiss();
            navigate(`/console/admin/environments/${enc(target)}/members`);
          }}>{msg.admin.env.membersAction}</a>
        )}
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
      onOpenChange={changeOpen}
      afterOpenChange={(visible) => {
        if (visible && open) (search.current ?? listRef.current)?.focus({ preventScroll: true });
      }}
      trigger="click"
      placement="bottom"
      classNames={{ root: "hi-env-popup" }}
      arrow={false}
      content={panel}
      styles={{ container: { padding: 0 } }}
    >
      <button
        ref={trigger}
        type="button"
        aria-controls={open ? listId : undefined}
        className={[p.switch, open ? p.isOpen : "", platform ? p.global : ""].join(" ")}
        aria-haspopup="listbox"
        aria-expanded={open}
        title={platform ? T.header.globalHint : undefined}
        onKeyDown={(ev) => {
          if (ev.key === "ArrowDown" && !open) { ev.preventDefault(); changeOpen(true); }
          else if (open) onKeyDown(ev);
        }}
      >
        {platform ? (
          <>
            <Globe size={16} aria-hidden className={p.globe} />
            <span className={p.switchName}>{T.header.global}</span>
          </>
        ) : (
          <>
            {current && <EnvClassTag cls={current.class} />}
            <span className={p.switchName}>{current?.name || T.envPanel.title}</span>
          </>
        )}
        <ChevronDown size={16} aria-hidden className={p.chev} />
      </button>
    </Popover>
  );
}
