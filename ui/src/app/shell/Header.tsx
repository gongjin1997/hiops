// 页头（DESIGN.md 3.2）：菜单按钮、标志与产品名、面包屑（兼作页面标题）……搜索、环境切换、帮助、账号。
import { Fragment, useState } from "react";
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

export function Header({ crumbs, homeHref, env, platform, production, user, canManageEnvs, stayWhere, onToggleNav, onOpenSearch, onOpenEnvSwitcher, narrow }: HeaderProps) {
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [dialog, setDialog] = useState<null | "shortcuts" | "about" | "whatsNew">(null);

  const logout = async () => {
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
        if (!(domEvent.target instanceof Element && domEvent.target.closest("a"))) {
          window.open("/console/help", "_blank", "noopener,noreferrer");
        }
      },
    },
    { key: "shortcuts", label: H.shortcuts, onClick: () => setDialog("shortcuts") },
    { key: "whatsNew", label: H.whatsNew, onClick: () => setDialog("whatsNew") },
    { key: "about", label: H.about, onClick: () => setDialog("about") },
  ];
  // 账号菜单（5.20，2026-12-12 改）：姓名行可点，进基本资料；四个分区直达，不再只有一个“个人账号”
  const accountItems: MenuProps["items"] = [
    {
      key: "who",
      onClick: () => navigate("/account/profile"),
      label: (
        <div className={s.whoLine}>
          <div className="hi-strong">{user?.name}</div>
          <div className="hi-hint">{user?.username}</div>
        </div>
      ),
    },
    { type: "divider" },
    ...ACCOUNT_SECTIONS.map((k) => ({ key: k, label: msg.account.sections[k], onClick: () => navigate(`/account/${k}`) })),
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
        <Dropdown menu={{ items: helpItems }} trigger={["click"]} placement="bottomRight">
          <span>
            <IconButton label={H.help} icon={<CircleHelp size={20} aria-hidden />} />
          </span>
        </Dropdown>
        <Dropdown menu={{ items: accountItems }} trigger={["click"]} placement="bottomRight">
          <button type="button" className={s.account} aria-label={H.account}>
            <span className={s.avatar} aria-hidden>{(user?.name || user?.username || "?").slice(0, 1)}</span>
            <span className={s.accountName}>{user?.name}</span>
            <ChevronDown size={16} aria-hidden />
          </button>
        </Dropdown>
      </div>
      <Modal open={dialog === "shortcuts"} title={msg.shell.shortcuts.title} footer={null} onCancel={() => setDialog(null)} width={520}>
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
      <Modal open={dialog === "whatsNew"} title={msg.shell.whatsNew.title} footer={null} onCancel={() => setDialog(null)} width={800}>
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
      <AboutDialog open={dialog === "about"} onClose={() => setDialog(null)} />
    </header>
  );
}

function AboutDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const boot = useBootstrapInfo(open);
  const version = orEmpty(boot.data?.version);
  return (
    <Modal open={open} title={msg.shell.about.title} footer={null} onCancel={onClose} width={440}>
      <dl className={s.aboutList}>
        <dt>{msg.shell.about.version}</dt>
        <dd className="hi-mono">{version}</dd>
        <dt>{msg.shell.about.buildTime}</dt>
        <dd className="hi-mono"><Time value={boot.data?.buildTime} /></dd>
      </dl>
    </Modal>
  );
}
