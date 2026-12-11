// 应用根组件：ErrorBoundary + ToastProvider + RouterProvider + AuthProvider + 旧地址跳转与登录拦截。
import React, { Component, useEffect } from "react";
import { AuthProvider, useAuth } from "../lib/auth";
import { RouterProvider, useRouter } from "../lib/router";
import { Button, EmptyState, LoadingSkeleton, PageCard, ToastProvider, useToast } from "../components";
import LoginPage from "../features/auth/LoginPage";
import { ConsoleRoutes } from "./routes";

class AppErrorBoundary extends Component {
  constructor(props) {
    super(props);
    this.state = { error: null };
  }

  static getDerivedStateFromError(error) {
    return { error };
  }

  render() {
    if (this.state.error) {
      return (
        <div style={{ padding: 24, height: "100vh", display: "flex" }}>
          <PageCard>
            <EmptyState
              page
              icon="x-circle"
              title="页面出错了"
              desc={this.state.error?.message || "渲染异常，请刷新页面重试。"}
              action={<Button variant="primary" onClick={() => window.location.reload()}>刷新页面</Button>}
            />
          </PageCard>
        </div>
      );
    }
    return this.props.children;
  }
}

function AppRouterGate() {
  const { pathname, search, navigate } = useRouter();
  const { status, defaultEnvId, user } = useAuth();
  const toast = useToast();

  // 服务端旧地址重定向携带的下线提示
  useEffect(() => {
    const sp = new URLSearchParams(search);
    const notice = sp.get("notice");
    if (notice) {
      toast.info(notice);
      sp.delete("notice");
      const qs = sp.toString();
      navigate(qs ? `${pathname}?${qs}` : pathname, { replace: true });
    }
  }, [pathname, search, navigate, toast]);

  // 根路径与 /console 落到默认环境运维总览
  useEffect(() => {
    if (status !== "authenticated") return;
    if (pathname === "/" || pathname === "/console" || pathname === "/console/") {
      if (defaultEnvId) {
        navigate(`/console/env/${encodeURIComponent(defaultEnvId)}/home`, { replace: true });
      } else if (user?.isAdmin) {
        navigate("/console/admin/environments", { replace: true });
      } else {
        navigate("/account/profile", { replace: true });
      }
    }
  }, [status, pathname, defaultEnvId, user, navigate]);

  const isAuthPage = pathname === "/login" || pathname === "/activate";

  useEffect(() => {
    if (status === "unauthenticated" && !isAuthPage) {
      const next = pathname && pathname !== "/" ? `?next=${encodeURIComponent(pathname + window.location.search)}` : "";
      navigate(`/login${next}`, { replace: true });
    }
  }, [status, isAuthPage, pathname, navigate]);

  if (pathname === "/login") return <LoginPage mode="login" />;
  if (pathname === "/activate") return <LoginPage mode="activate" />;

  if (status === "loading") {
    return (
      <div style={{ padding: 24, height: "100vh", display: "flex" }}>
        <PageCard><LoadingSkeleton rows={8} /></PageCard>
      </div>
    );
  }

  if (status === "unauthenticated") {
    return <LoginPage mode="login" />;
  }

  return <ConsoleRoutes />;
}

export default function App() {
  return (
    <AppErrorBoundary>
      <ToastProvider>
        <RouterProvider>
          <AuthProvider>
            <AppRouterGate />
          </AuthProvider>
        </RouterProvider>
      </ToastProvider>
    </AppErrorBoundary>
  );
}
