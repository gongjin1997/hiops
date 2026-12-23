import { createBrowserRouter, Navigate, RouterProvider } from "react-router";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App as AntApp, Button, ConfigProvider } from "antd";
import zhCN from "antd/locale/zh_CN";
import { LoaderCircle } from "lucide-react";
import { drawerConfig, modalConfig, theme } from "@/design/theme";
import { ApiError } from "@/lib/api";
import { LoginPage } from "@/login/LoginPage";
import { InstallList } from "@/installs/InstallList";
import { InstallForm } from "@/installs/InstallForm";
import { InstallPage } from "@/installs/InstallPage";
import { HostsPage } from "@/hosts/HostsPage";
import { PackagesPage } from "@/packages/PackagesPage";
import { EventsPage } from "@/events/EventsPage";
import { SettingsPage } from "@/settings/SettingsPage";
import { Shell } from "./Shell";
import { State } from "./ui";

const client = new QueryClient({
  defaultOptions: { queries: { retry: (n, e) => n < 2 && !(e instanceof ApiError && e.status >= 400), staleTime: 1000 } },
});

/** 页面自己出错时不白屏，给个刷新的出口。左边的菜单还在，也可以去别的页面。 */
const crashed = (
  <State title="页面出错了" action={<Button onClick={() => window.location.reload()}>刷新页面</Button>}>
    刷新后再试；还是不行的话，把浏览器控制台里的错误发给开发人员。
  </State>
);

/** 按钮转圈用自己的图标：组件库自带的要等收起的动画放完才消失，点得快、或者系统关了动画效果时会一直留在那里。 */
const spinner = <LoaderCircle className="hi-spin" size={14} role="img" aria-label="正在处理" />;

const router = createBrowserRouter([
  { path: "/login", element: <LoginPage />, errorElement: crashed },
  {
    element: <Shell />,
    errorElement: crashed,
    children: [{
      errorElement: crashed,
      children: [
        { path: "/installs", element: <InstallList /> },
        { path: "/installs/new", element: <InstallForm /> },
        { path: "/installs/:id", element: <InstallPage /> },
        { path: "/installs/:id/change", element: <InstallForm /> },
        { path: "/hosts", element: <HostsPage /> },
        { path: "/packages", element: <PackagesPage /> },
        { path: "/events", element: <EventsPage /> },
        { path: "/settings", element: <SettingsPage /> },
        { path: "*", element: <Navigate to="/installs" replace /> },
      ],
    }],
  },
]);

export function App() {
  return (
    <ConfigProvider locale={zhCN} theme={theme} modal={modalConfig} drawer={drawerConfig} button={{ autoInsertSpace: false, loadingIcon: spinner }}>
      <AntApp style={{ height: "100%" }}>
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </AntApp>
    </ConfigProvider>
  );
}
