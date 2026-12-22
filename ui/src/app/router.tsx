// 路由表（DESIGN.md 2.8、9.3）：外壳、认证和 lib 在主包里；每个导航分组是一个懒加载分块。
import { createBrowserRouter, Navigate } from "react-router";
import { AppShell } from "./shell/AppShell";
import { AdminIndex, ConsoleIndex, NotFound, RequireSession, RouteError } from "./guards";

// 首屏加载路由分块时的占位：外壳已在，这里不画东西（避免 React Router 的“缺少 HydrateFallback”警告）
const hydrate = <span hidden />;

const group = (path: string, load: () => Promise<{ Component: React.ComponentType }>) => ({
  path,
  lazy: load,
  errorElement: <RouteError />,
  hydrateFallbackElement: hydrate,
});

export const router = createBrowserRouter([
  { path: "/login", lazy: () => import("@/features/auth/routes"), errorElement: <RouteError />, hydrateFallbackElement: hydrate },
  { path: "/activate", element: <Navigate to="/login" replace /> },
  {
    element: <RequireSession />,
    children: [
      {
        path: "/account/*",
        element: <AppShell scope="platform" />,
        children: [group("*", () => import("@/features/account/routes"))],
      },
      { path: "/console", element: <ConsoleIndex /> },
      {
        path: "/console/help",
        element: <AppShell scope="platform" />,
        children: [{ index: true, lazy: () => import("./help/routes"), errorElement: <RouteError />, hydrateFallbackElement: hydrate }],
      },
      {
        path: "/console/components",
        element: <AppShell scope="platform" />,
        children: [{ index: true, lazy: () => import("./showcase/routes"), errorElement: <RouteError />, hydrateFallbackElement: hydrate }],
      },
      {
        path: "/console/admin",
        element: <AppShell scope="platform" />,
        children: [
          { index: true, element: <AdminIndex /> },
          group("*", () => import("@/features/admin/routes")),
        ],
      },
      {
        path: "/console/env/:env",
        element: <AppShell scope="env" />,
        children: [
          { index: true, element: <Navigate to="home" replace /> },
          group("home/*", () => import("@/features/home/routes")),
          group("delivery/*", () => import("@/features/delivery/routes")),
          group("release/*", () => import("@/features/release/routes")),
          group("apps/*", () => import("@/features/apps/routes")),
          group("assets/*", () => import("@/features/assets/routes")),
          group("config/*", () => import("@/features/config/routes")),
          group("ops/*", () => import("@/features/ops/routes")),
          group("api/*", () => import("@/features/api/routes")),
          group("monitor/*", () => import("@/features/monitor/routes")),
          group("audit/*", () => import("@/features/audit/routes")),
          { path: "*", element: <NotFound /> },
        ],
      },
      { path: "/console/*", element: <AppShell scope="platform" />, children: [{ path: "*", element: <NotFound /> }] },
    ],
  },
  { path: "*", element: <Navigate to="/console" replace /> },
]);
