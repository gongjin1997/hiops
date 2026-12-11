// 页头弹出层：全局搜索面板（Ctrl+K，认旧菜单名）、环境面板、帮助菜单、账号菜单（DESIGN.md 3.2 & 5.31）。
import React, { useEffect, useMemo, useRef, useState } from "react";
import { Icon, Button, EnvTag, Modal, IconButton } from "../components";
import { ALL_NAV_LEAVES, buildNavPath } from "../lib/nav-manifest";
import { useAuth, isPlatformPath } from "../lib/auth";
import { useRouter } from "../lib/router";
import { brand, commonCopy, shortcuts } from "../i18n/zh-CN";
import { formatRelativeTime } from "../lib/format";

export function SearchPalette({ open, onClose }) {
  const { activeEnvId, navigation } = useAuth();
  const { navigate, recent } = useRouter();
  const [query, setQuery] = useState("");
  const [cursor, setCursor] = useState(0);
  const inputRef = useRef(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useEffect(() => {
    if (!open) return undefined;
    setQuery("");
    setCursor(0);
    window.setTimeout(() => inputRef.current?.focus(), 20);
    const onKey = (e) => {
      if (e.key === "Escape") onCloseRef.current();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open]);

  const visibleKeys = useMemo(() => {
    const s = new Set();
    (navigation || []).forEach((n) => {
      s.add(n.key);
      (n.children || []).forEach((c) => s.add(c.key));
    });
    return s;
  }, [navigation]);

  const results = useMemo(() => {
    const q = query.trim().toLowerCase();
    const candidates = ALL_NAV_LEAVES.filter((leaf) => visibleKeys.size === 0 || visibleKeys.has(leaf.key));
    if (!q) {
      return candidates.slice(0, 8).map((leaf) => ({ leaf, matchedAlias: "" }));
    }
    const out = [];
    for (const leaf of candidates) {
      const nameHit = leaf.name.toLowerCase().includes(q) || (leaf.groupName && leaf.groupName.toLowerCase().includes(q));
      const aliasHit = (leaf.aliases || []).find((a) => a.toLowerCase().includes(q));
      if (nameHit || aliasHit) {
        out.push({ leaf, matchedAlias: !nameHit && aliasHit ? aliasHit : "" });
      }
    }
    return out.slice(0, 12);
  }, [query, visibleKeys]);

  if (!open) return null;

  function openLeaf(leaf) {
    onClose();
    navigate(buildNavPath(leaf, activeEnvId));
  }

  function handleKeyDown(e) {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setCursor((c) => Math.min(c + 1, Math.max(results.length - 1, 0)));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setCursor((c) => Math.max(c - 1, 0));
    } else if (e.key === "Enter" && results[cursor]) {
      e.preventDefault();
      openLeaf(results[cursor].leaf);
    }
  }

  return (
    <>
      <div className="mask" onClick={onClose} />
      <div className="palette" role="dialog" aria-modal="true" aria-label="全局搜索">
        <div className="palette-input">
          <Icon name="search" size={20} />
          <input
            ref={inputRef}
            value={query}
            placeholder="搜索菜单或输入旧菜单名（如：资源管理、我的模板、栏目管理）"
            aria-label="搜索菜单"
            onChange={(e) => {
              setQuery(e.target.value);
              setCursor(0);
            }}
            onKeyDown={handleKeyDown}
          />
          <kbd className="kbd">Esc</kbd>
        </div>
        <div className="palette-body">
          {!query && recent.length > 0 ? (
            <>
              <div className="option-group">最近访问</div>
              {recent.map((r) => (
                <button
                  key={r.path}
                  type="button"
                  className="palette-row"
                  onClick={() => {
                    onClose();
                    navigate(r.path);
                  }}
                >
                  <Icon name="history" size={16} />
                  <span style={{ flex: 1 }}>{r.title}</span>
                  <span className="hint">{formatRelativeTime(r.visitedAt)}</span>
                </button>
              ))}
            </>
          ) : null}
          <div className="option-group">{query ? "匹配的页面" : "常用页面"}</div>
          {results.length === 0 ? (
            <div style={{ padding: "24px 16px", textAlign: "center" }} className="hint">
              未找到“{query}”，请换个关键词或输入旧菜单名
            </div>
          ) : results.map(({ leaf, matchedAlias }, idx) => (
            <button
              key={leaf.key}
              type="button"
              className={`palette-row ${idx === cursor ? "is-active" : ""}`}
              onMouseEnter={() => setCursor(idx)}
              onClick={() => openLeaf(leaf)}
            >
              <Icon name="box" size={16} />
              <div style={{ flex: 1, minWidth: 0 }}>
                <div>
                  {leaf.groupName ? <span className="muted">{leaf.groupName} › </span> : null}
                  <strong>{leaf.name}</strong>
                </div>
                {matchedAlias ? <div className="hint">原名匹配：{matchedAlias}</div> : null}
              </div>
              <span className="hint">Enter</span>
            </button>
          ))}
        </div>
        <div className="palette-foot">
          <span>↑ ↓ 选择</span>
          <span>Enter 打开</span>
          <span>Esc 关闭</span>
          <span style={{ marginLeft: "auto" }}>也可以输入旧菜单名</span>
        </div>
      </div>
    </>
  );
}

const CLASS_ORDER = { production: 0, staging: 1, development: 2, custom: 3 };

export function EnvSwitcher({ currentCrumb }) {
  const { pathname, navigate } = useRouter();
  const { environments, activeEnv, activeEnvId, switchEnvironment, hasPermission } = useAuth();
  const [open, setOpen] = useState(false);
  const [filter, setFilter] = useState("");
  const wrapRef = useRef(null);

  const platform = isPlatformPath(pathname);

  useEffect(() => {
    if (!open) return undefined;
    const onDocClick = (e) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target)) setOpen(false);
    };
    const onKey = (e) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onDocClick);
    window.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDocClick);
      window.removeEventListener("keydown", onKey);
    };
  }, [open]);

  const sorted = useMemo(() => {
    const q = filter.trim().toLowerCase();
    return [...(environments || [])]
      .filter((e) => !q || String(e.name || e.id).toLowerCase().includes(q))
      .sort((a, b) => {
        const oa = CLASS_ORDER[a.class || "custom"] ?? 3;
        const ob = CLASS_ORDER[b.class || "custom"] ?? 3;
        if (oa !== ob) return oa - ob;
        return String(a.name || a.id).localeCompare(String(b.name || b.id), "zh-CN");
      });
  }, [environments, filter]);

  return (
    <div ref={wrapRef} style={{ position: "relative" }}>
      <button
        type="button"
        className={`env-switch ${platform ? "is-global" : ""} ${open ? "is-open" : ""}`.trim()}
        aria-haspopup="listbox"
        aria-expanded={open}
        title={platform ? "平台级页面不区分环境" : `当前环境：${activeEnv?.name || activeEnvId}`}
        onClick={() => setOpen((v) => !v)}
      >
        {platform ? (
          <>
            <Icon name="globe" size={16} />
            <span className="name">{commonCopy.globalScope}</span>
          </>
        ) : (
          <>
            <EnvTag envClass={activeEnv?.class || "custom"} />
            <span className="name">{activeEnv?.name || activeEnvId}</span>
          </>
        )}
        <Icon name="chev-down" size={14} />
      </button>
      {open ? (
        <div
          className="env-panel"
          role="listbox"
          aria-label="切换环境"
          style={{ position: "absolute", top: "calc(100% + 4px)", right: 0, zIndex: "var(--hi-z-popup)" }}
        >
          {environments.length > 8 ? (
            <div style={{ padding: "4px 4px 8px" }}>
              <div className="input sm">
                <Icon name="search" size={14} />
                <input
                  value={filter}
                  placeholder="搜索环境"
                  aria-label="搜索环境"
                  onChange={(e) => setFilter(e.target.value)}
                />
              </div>
            </div>
          ) : null}
          <div className="env-panel-list">
            {sorted.map((env) => {
              const on = !platform && env.id === activeEnvId;
              return (
                <button
                  key={env.id}
                  type="button"
                  role="option"
                  aria-selected={on}
                  className={`env-panel-row ${on ? "is-on" : ""}`}
                  onClick={() => {
                    setOpen(false);
                    switchEnvironment(env.id);
                  }}
                >
                  <EnvTag envClass={env.class || "custom"} />
                  <span className="truncate" style={{ flex: 1 }}>{env.name || env.id}</span>
                  {env.role ? <span className="hint">{env.role}</span> : null}
                  {on ? <Icon name="check" size={14} /> : null}
                </button>
              );
            })}
          </div>
          <div className="env-panel-foot">
            <span className="truncate">
              {platform ? "选择环境进入运维总览" : `切换后停留在“${currentCrumb || "当前页"}”`}
            </span>
            {hasPermission("system.environment:read") ? (
              <Button
                variant="link"
                onClick={() => {
                  setOpen(false);
                  navigate("/console/admin/environments");
                }}
              >
                管理环境
              </Button>
            ) : null}
          </div>
        </div>
      ) : null}
    </div>
  );
}

export function HelpAndAccountMenus() {
  const { user, logout } = useAuth();
  const { navigate } = useRouter();
  const [helpOpen, setHelpOpen] = useState(false);
  const [acctOpen, setAcctOpen] = useState(false);
  const [modalKind, setModalKind] = useState(""); // shortcuts | about
  const helpRef = useRef(null);
  const acctRef = useRef(null);

  useEffect(() => {
    const onDoc = (e) => {
      if (helpRef.current && !helpRef.current.contains(e.target)) setHelpOpen(false);
      if (acctRef.current && !acctRef.current.contains(e.target)) setAcctOpen(false);
    };
    const onKey = (e) => {
      if (e.key === "Escape") {
        setHelpOpen(false);
        setAcctOpen(false);
      }
    };
    document.addEventListener("mousedown", onDoc);
    window.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDoc);
      window.removeEventListener("keydown", onKey);
    };
  }, []);

  const displayName = user?.name || user?.username || "用户";
  const initial = displayName.slice(0, 1).toUpperCase();

  return (
    <div className="shell-tools">
      <div ref={helpRef} style={{ position: "relative" }}>
        <IconButton icon="help" label="帮助" onClick={() => setHelpOpen((v) => !v)} />
        {helpOpen ? (
          <div className="dropdown" role="menu" style={{ position: "absolute", top: "calc(100% + 4px)", right: 0, zIndex: "var(--hi-z-popup)" }}>
            <button type="button" role="menuitem" className="option" onClick={() => { setHelpOpen(false); setModalKind("shortcuts"); }}>
              键盘快捷键
            </button>
            <button type="button" role="menuitem" className="option" onClick={() => { setHelpOpen(false); navigate("/console/components"); }}>
              组件与设计规范
            </button>
            <button type="button" role="menuitem" className="option" onClick={() => { setHelpOpen(false); setModalKind("about"); }}>
              版本信息
            </button>
          </div>
        ) : null}
      </div>

      <div ref={acctRef} style={{ position: "relative" }}>
        <button
          type="button"
          className="account"
          aria-haspopup="menu"
          aria-expanded={acctOpen}
          onClick={() => setAcctOpen((v) => !v)}
        >
          <span className="avatar" aria-hidden="true">{initial}</span>
          <span>{displayName}</span>
          <Icon name="chev-down" size={14} />
        </button>
        {acctOpen ? (
          <div className="dropdown" role="menu" style={{ position: "absolute", top: "calc(100% + 4px)", right: 0, zIndex: "var(--hi-z-popup)", minWidth: 184 }}>
            <div style={{ padding: "8px 12px" }}>
              <div style={{ fontWeight: 600 }}>{displayName}</div>
              <div className="hint mono">{user?.username || "—"}</div>
            </div>
            <div className="option-divider" />
            <button type="button" role="menuitem" className="option" onClick={() => { setAcctOpen(false); navigate("/account/profile"); }}>
              <Icon name="user" size={15} />
              <span>个人账号</span>
            </button>
            <div className="option-divider" />
            <button type="button" role="menuitem" className="option is-danger" onClick={() => { setAcctOpen(false); logout(); }}>
              <Icon name="logout" size={15} />
              <span>退出登录</span>
            </button>
          </div>
        ) : null}
      </div>

      <Modal open={modalKind === "shortcuts"} title="键盘快捷键" onClose={() => setModalKind("")}>
        <table className="table compact inset">
          <thead>
            <tr><th>快捷键</th><th>说明</th></tr>
          </thead>
          <tbody>
            {shortcuts.map((s) => (
              <tr key={s.keys}>
                <td className="mono">{s.keys}</td>
                <td>{s.desc}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </Modal>

      <Modal open={modalKind === "about"} size="sm" title="版本信息" onClose={() => setModalKind("")}>
        <dl className="desc cols-2">
          <div><dt>产品名称</dt><dd>{brand.fullName}</dd></div>
          <div><dt>中文名称</dt><dd>{brand.zhFullName}</dd></div>
          <div><dt>界面简称</dt><dd>{brand.shortName}</dd></div>
          <div><dt>接口版本</dt><dd className="mono">/api/v1</dd></div>
        </dl>
      </Modal>
    </div>
  );
}
