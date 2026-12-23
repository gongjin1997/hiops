// 外壳：左边五个菜单，上面一行面包屑。面包屑最后一项就是页面标题（h1），页面里不再写标题。
import { createContext, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { Link, NavLink, Outlet, useLocation, useNavigate } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { Button, Dropdown, Select } from "antd";
import { Boxes, ChevronDown, History, Rocket, Server, Settings2 } from "lucide-react";
import { api, whenSignedOut } from "@/lib/api";
import { chooseEnv, useCan, useEnv, useMe } from "@/lib/data";
import { Logo } from "@/components/Logo";
import { Loaded } from "./ui";
import { PasswordDialog } from "./PasswordDialog";
import s from "./shell.module.css";

export const menus = [
  { to: "/installs", label: "安装部署", icon: Rocket },
  { to: "/hosts", label: "主机资产", icon: Server },
  { to: "/packages", label: "安装包库", icon: Boxes },
  { to: "/events", label: "操作记录", icon: History },
  { to: "/settings", label: "系统设置", icon: Settings2, admin: true },
];

const CrumbContext = createContext<(text: string) => void>(() => {});
/** 在菜单名后面加一段，例如安装的名称。 */
export function useCrumb(text: string) {
  const set = useContext(CrumbContext);
  useEffect(() => { set(text); return () => set(""); }, [set, text]);
}

export function Shell() {
  const me = useMe();
  const admin = useCan("admin");
  const env = useEnv();
  const client = useQueryClient();
  const navigate = useNavigate();
  const location = useLocation();
  const [crumb, setCrumb] = useState("");
  const [password, setPassword] = useState(false);
  const here = location.pathname + location.search;
  useEffect(() => {
    whenSignedOut(() => navigate("/login?to=" + encodeURIComponent(here), { replace: true }));
    return () => whenSignedOut(() => {});
  }, [navigate, here]);
  const mustChange = me.data?.user.mustChange;
  useEffect(() => { if (mustChange) navigate("/login?to=" + encodeURIComponent(here), { replace: true }); }, [mustChange, navigate, here]);

  const menu = menus.find((m) => location.pathname.startsWith(m.to));
  const site = me.data?.settings.site;
  useEffect(() => { document.title = [crumb || menu?.label, site || "运维平台"].filter(Boolean).join(" · "); }, [crumb, menu, site]);
  const logout = async () => {
    await api.post("/logout").catch(() => undefined);
    client.clear();
    navigate("/login", { replace: true });
  };
  const envs = me.data?.envs ?? [];
  const items = useMemo(() => [{ key: "password", label: "修改密码" }, { key: "logout", label: "退出登录" }], []);

  if (!me.data || mustChange) return <div className={s.main} style={{ height: "100vh" }}><Loaded query={me}>{() => null}</Loaded></div>;
  return (
    <CrumbContext.Provider value={setCrumb}>
      <div className={s.shell}>
        <header className={s.header}>
          <Link to="/installs" className={s.brand}><Logo size={24} />运维平台</Link>
          <Crumb menu={menu} crumb={crumb} />
          {site && <span className={s.site} title={site}>{site}</span>}
          {envs.length > 1 && (
            <Select aria-label="环境" value={env} onChange={(v) => { chooseEnv(v); if (menu) navigate(menu.to); }} popupMatchSelectWidth={false}
              options={envs.map((e) => ({ value: e.id, label: e.name }))} />
          )}
          <Dropdown trigger={["click"]} menu={{ items, onClick: ({ key }) => (key === "logout" ? void logout() : setPassword(true)) }}>
            <Button type="text">{me.data.user.name || me.data.user.username}<ChevronDown size={14} aria-hidden /></Button>
          </Dropdown>
        </header>
        <nav className={s.nav} aria-label="主导航">
          {menus.filter((m) => admin || !m.admin).map((m) => (
            <NavLink key={m.to} to={m.to} className={({ isActive }) => (isActive ? `${s.item} ${s.active}` : s.item)}>
              <m.icon size={16} aria-hidden />{m.label}
            </NavLink>
          ))}
          <div className={`${s.version} hi-hint`}>版本 {me.data.version}</div>
        </nav>
        <main className={s.main}><Outlet /></main>
      </div>
      <PasswordDialog open={password} onClose={() => setPassword(false)} />
    </CrumbContext.Provider>
  );
}

function Crumb({ menu, crumb }: { menu?: (typeof menus)[number]; crumb: string }): ReactNode {
  if (!menu) return <div className={s.crumb} />;
  if (!crumb) return <div className={s.crumb}><h1>{menu.label}</h1></div>;
  return <nav className={s.crumb} aria-label="位置"><Link to={menu.to}>{menu.label}</Link><span className={s.sep} aria-hidden>/</span><h1 title={crumb}>{crumb}</h1></nav>;
}
