// 手机底部导航（DESIGN.md 3.6）：总览、菜单、搜索、我的四个入口放在屏幕底部，单手拇指够得着。
// 顶栏在手机上就不再放菜单和搜索按钮。
import { Link, useLocation } from "react-router";
import { House, LayoutGrid, Search, UserRound } from "lucide-react";
import { msg } from "@/i18n";
import s from "./shell.module.css";

const T = msg.shell.header.tabs;

export function TabBar({ homeHref, onMenu, onSearch, menuOpen }: { homeHref: string; onMenu: () => void; onSearch: () => void; menuOpen: boolean }) {
  const { pathname } = useLocation();
  const atHome = pathname === homeHref;
  const atAccount = pathname.startsWith("/account");
  return (
    <nav className={s.tabBar} aria-label={T.label}>
      <Link to={homeHref} className={s.tab} aria-current={atHome ? "page" : undefined}>
        <House size={22} aria-hidden />
        <span>{T.home}</span>
      </Link>
      <button type="button" className={s.tab} onClick={onMenu} aria-expanded={menuOpen} data-active={!atHome && !atAccount ? "" : undefined}>
        <LayoutGrid size={22} aria-hidden />
        <span>{T.menu}</span>
      </button>
      <button type="button" className={s.tab} onClick={onSearch}>
        <Search size={22} aria-hidden />
        <span>{T.search}</span>
      </button>
      <Link to="/account/profile" className={s.tab} aria-current={atAccount ? "page" : undefined}>
        <UserRound size={22} aria-hidden />
        <span>{T.account}</span>
      </Link>
    </nav>
  );
}
