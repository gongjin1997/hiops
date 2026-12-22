// 页头（DESIGN.md 3.2、8.8）：菜单按钮、标志与产品名、面包屑（兼作页面标题）……搜索、环境切换、帮助、账号。
import { Fragment, useEffect, useId, useRef, useState, type KeyboardEvent, type RefObject } from "react";
import { Link, useNavigate } from "react-router";
import { Dropdown, Modal, Tooltip, type MenuProps, Typography } from "antd";
import { ChevronDown, CircleHelp, Menu, Search } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { msg } from "@/i18n";
import { Logo } from "@/components/Logo/Logo";
import { authApi, useBootstrapInfo, type Actor } from "@/lib/auth";
import { orEmpty } from "@/lib/format";
import { broadcastAuthzSync, resetLastPermVersion } from "@/lib/request/client";
import { SiteInfo } from "./SiteInfo";
import { EnvSwitcher } from "./EnvSwitcher";
import type { Crumb } from "@/lib/page/meta";
import { NAV } from "../nav";
import s from "./shell.module.css";
import { IconButton, Time } from "@/foundation";

const H = msg.shell.header;
const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);
const ACCOUNT_SECTIONS = ["profile", "security", "sessions", "tokens"] as const;

export interface HeaderProps {
  crumbs: Crumb[];
  homeHref: string;
  env: string | undefined;
  platform: boolean;
  production: boolean;
  user: Actor | undefined;
  canManageEnvs: boolean;
  stayWhere?: string;
  onToggleNav: () => void;
  onOpenSearch: () => void;
  onOpenEnvSwitcher?: () => void;
  narrow: boolean;
}

/** 通用下拉菜单 Esc 回焦（与 RowActions 同口径）：Tab 进入菜单项后按 Esc 回到对应触发按钮，不干扰正常跳转或外部点击。 */
function useMenuEscReturn(triggerRef: RefObject<HTMLButtonElement | null>) {
  const menuId = useId();
  const [open, setOpen] = useState(false);
  const escFrameRef = useRef<number | undefined>(undefined);

  const cancelEscFrame = () => {
    if (escFrameRef.current !== undefined) {
      window.cancelAnimationFrame(escFrameRef.current);
      escFrameRef.current = undefined;
    }
  };

  useEffect(() => cancelEscFrame, []);

  const onOpenChange = (next: boolean) => {
    if (next) cancelEscFrame();
    setOpen(next);
  };

  const onEscape = (event: KeyboardEvent<HTMLElement>) => {
    if (!open || event.key !== "Escape" || event.nativeEvent.isComposing || event.altKey || event.ctrlKey || event.metaKey) return;
    event.preventDefault();
    event.stopPropagation();
    event.nativeEvent.stopPropagation?.();
    cancelEscFrame();
    triggerRef.current?.focus({ preventScroll: true });
    setOpen(false);
    escFrameRef.current = window.requestAnimationFrame(() => {
      escFrameRef.current = undefined;
      const menu = document.getElementById(menuId);
      const active = document.activeElement;
      if (!active || active === document.body || menu?.contains(active)) {
        triggerRef.current?.focus({ preventScroll: true });
      }
    });
  };

  return { menuId, open, setOpen, onOpenChange, onEscape };
}

export function Header({ crumbs, homeHref, env, platform, production, user, canManageEnvs, stayWhere, onToggleNav, onOpenSearch, onOpenEnvSwitcher, narrow }: HeaderProps) {
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [dialog, setDialog] = useState<null | "shortcuts" | "about" | "whatsNew">(null);
  const helpBtnRef = useRef<HTMLButtonElement>(null);
  const accountBtnRef = useRef<HTMLButtonElement>(null);
  const restoreHelpAfterModal = useRef(false);
  const modalFrameRef = useRef<number | undefined>(undefined);
  const helpMenu = useMenuEscReturn(helpBtnRef);
  const accountMenu = useMenuEscReturn(accountBtnRef);

  const cancelModalFrame = () => {
    if (modalFrameRef.current !== undefined) {
      window.cancelAnimationFrame(modalFrameRef.current);
      modalFrameRef.current = undefined;
    }
  };

  useEffect(() => cancelModalFrame, []);

  const openDialog = (kind: "shortcuts" | "about" | "whatsNew") => {
    cancelModalFrame();
    restoreHelpAfterModal.current = false;
    helpMenu.setOpen(false);
    setDialog(kind);
  };

  const closeDialog = () => {
    restoreHelpAfterModal.current = true;
    setDialog(null);
  };

  const handleModalAfterClose = () => {
    if (!restoreHelpAfterModal.current) return;
    restoreHelpAfterModal.current = false;
    const restoreIfLost = () => {
      const active = document.activeElement;
      if (!active || active === document.body || active.closest('[role="dialog"]') || active.querySelector('[role="dialog"]')) {
        helpBtnRef.current?.focus({ preventScroll: true });
      }
    };
    restoreIfLost();
    cancelModalFrame();
    modalFrameRef.current = window.requestAnimationFrame(() => {
      modalFrameRef.current = undefined;
      restoreIfLost();
    });
  };

  const logout = async () => {
    accountMenu.setOpen(false);
    try {
      await authApi.logout();
    } finally {
      resetLastPermVersion();
      broadcastAuthzSync("session-ended");
      void qc.cancelQueries();
      navigate("/login", { replace: true });
      window.setTimeout(() => qc.clear(), 0);
    }
  };

  const helpItems: MenuProps["items"] = [
    {
      key: "manual",
      label: (
        <a href="/console/help" target="_blank" rel="noopener noreferrer">
          {H.manual}
        </a>
      ),
      onClick: ({ domEvent }) => {
        helpMenu.setOpen(false);
        if (!(domEvent.target instanceof Element && domEvent.target.closest("a"))) {
          window.open("/console/help", "_blank", "noopener,noreferrer");
        }
      },
    },
    { key: "shortcuts", label: H.shortcuts, onClick: () => openDialog("shortcuts") },
    { key: "whatsNew", label: H.whatsNew, onClick: () => openDialog("whatsNew") },
    { key: "about", label: H.about, onClick: () => openDialog("about") },
  ];
  // 账号菜单（5.20，2026-12-12 改）：姓名行可点，进基本资料；四个分区直达，不再只有一个“个人账号”
  const accountItems: MenuProps["items"] = [
    {
      key: "who",
      onClick: () => {
        accountMenu.setOpen(false);
        navigate("/account/profile");
      },
      label: (
        <div className={s.whoLine}>
          <div className="hi-strong">{user?.name}</div>
          <div className="hi-hint">{user?.username}</div>
        </div>
      ),
    },
    { type: "divider" },
    ...ACCOUNT_SECTIONS.map((k) => ({
      key: k,
      label: msg.account.sections[k],
      onClick: () => {
        accountMenu.setOpen(false);
        navigate(`/account/${k}`);
      },
    })),
    { type: "divider" },
    { key: "logout", label: H.logout, onClick: () => void logout() },
  ];

  const last = crumbs[crumbs.length - 1];
  return (
    <header className={[s.header, production ? s.production : ""].join(" ")}>
      <div className={s.brand}>
        <IconButton label={narrow ? H.openNav : H.toggleNav} icon={<Menu size={20} aria-hidden />} onClick={onToggleNav} />
        <Link to={homeHref} className={s.logo} aria-label={H.home}>
          <Logo size={24} />
          <span>{msg.common.product}</span>
        </Link>
      </div>
      <nav className={s.crumb} aria-label={H.breadcrumb}>
        {crumbs.slice(0, -1).map((c, i) => (
          <Fragment key={`${c.label}-${i}`}>
            {c.to ? <Link to={c.to} className={s.crumbText}>{c.label}</Link> : <span className={s.crumbText}>{c.label}</span>}
            <span className={s.crumbSep} aria-hidden>/</span>
          </Fragment>
        ))}
        {last && (
          <Tooltip title={last.label} mouseEnterDelay={0.6}>
            <h1 className={s.crumbCurrent}>{last.label}</h1>
          </Tooltip>
        )}
      </nav>
      <div className={s.spacer}><SiteInfo /></div>
      <button type="button" className={s.search} onClick={onOpenSearch} aria-label={H.search} aria-keyshortcuts={isMac ? "Meta+K" : "Control+K"}>
        <Search size={16} aria-hidden />
        <span>{H.search}</span>
        <Typography.Text keyboard>{isMac ? H.searchShortcutMac : H.searchShortcut}</Typography.Text>
      </button>
      <EnvSwitcher env={env} platform={platform} canManage={canManageEnvs} stayWhere={stayWhere} onOpen={onOpenEnvSwitcher} />
      <div className={s.tools}>
        <Dropdown
          open={helpMenu.open}
          onOpenChange={helpMenu.onOpenChange}
          menu={{ items: helpItems, id: helpMenu.menuId, onKeyDownCapture: helpMenu.onEscape }}
          trigger={["click"]}
          placement="bottomRight"
        >
          <span>
            <IconButton
              ref={helpBtnRef}
              label={H.help}
              icon={<CircleHelp size={20} aria-hidden />}
              aria-haspopup="menu"
              aria-expanded={helpMenu.open}
              aria-controls={helpMenu.open ? helpMenu.menuId : undefined}
              onKeyDown={helpMenu.onEscape}
            />
          </span>
        </Dropdown>
        <Dropdown
          open={accountMenu.open}
          onOpenChange={accountMenu.onOpenChange}
          menu={{ items: accountItems, id: accountMenu.menuId, onKeyDownCapture: accountMenu.onEscape }}
          trigger={["click"]}
          placement="bottomRight"
        >
          <button
            ref={accountBtnRef}
            type="button"
            className={s.account}
            aria-label={H.account}
            aria-haspopup="menu"
            aria-expanded={accountMenu.open}
            aria-controls={accountMenu.open ? accountMenu.menuId : undefined}
            onKeyDown={accountMenu.onEscape}
          >
            <span className={s.avatar} aria-hidden>{(user?.name || user?.username || "?").slice(0, 1)}</span>
            <span className={s.accountName}>{user?.name}</span>
            <ChevronDown size={16} aria-hidden />
          </button>
        </Dropdown>
      </div>
      <Modal open={dialog === "shortcuts"} title={msg.shell.shortcuts.title} footer={null} onCancel={closeDialog} afterClose={handleModalAfterClose} width={520}>
        <table className={s.shortcutTable}>
          <tbody>
            {msg.shell.shortcuts.items.map(([k, v]) => (
              <tr key={k}>
                <td><Typography.Text keyboard>{k}</Typography.Text></td>
                <td>{v}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </Modal>
      <Modal open={dialog === "whatsNew"} title={msg.shell.whatsNew.title} footer={null} onCancel={closeDialog} afterClose={handleModalAfterClose} width={800}>
        <p className="hi-muted">{msg.shell.whatsNew.intro}</p>
        <div className={s.whatsNew}>
          {NAV.filter((g) => g.children || g.aliases?.length).map((g) => (
            <div key={g.key} className={s.whatsNewGroup}>
              <div className="hi-strong">{g.label}</div>
              {(g.children ?? []).map((c) => (
                <div key={c.key} className="hi-hint">
                  {c.label}
                  {c.aliases.length ? msg.shell.whatsNew.formerly(c.aliases) : ""}
                </div>
              ))}
            </div>
          ))}
        </div>
      </Modal>
      <AboutDialog open={dialog === "about"} onClose={closeDialog} afterClose={handleModalAfterClose} />
    </header>
  );
}

function AboutDialog({ open, onClose, afterClose }: { open: boolean; onClose: () => void; afterClose: () => void }) {
  const boot = useBootstrapInfo(open);
  const version = orEmpty(boot.data?.version);
  return (
    <Modal open={open} title={msg.shell.about.title} footer={null} onCancel={onClose} afterClose={afterClose} width={440}>
      <dl className={s.aboutList}>
        <dt>{msg.shell.about.version}</dt>
        <dd className="hi-mono">{version}</dd>
        <dt>{msg.shell.about.buildTime}</dt>
        <dd className="hi-mono"><Time value={boot.data?.buildTime} /></dd>
      </dl>
    </Modal>
  );
}
