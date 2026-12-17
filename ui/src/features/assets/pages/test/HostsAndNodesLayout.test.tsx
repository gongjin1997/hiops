import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { msg } from "@/i18n";
import { ConfirmProvider } from "@/foundation";
import { HostsPage } from "../HostsPage";
import { NodesPage } from "../NodesPage";

afterEach(() => {
  cleanup();
  window.localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function renderAssets(path: string, routePath: string, element: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.me, { user: { id: "u1", name: "平台管理员", isAdmin: true, subjectType: "user" } });
  client.setQueryData(envKeys.list, [{ id: "lab", appId: "app-lab", name: "实施验证", class: "staging" }]);
  client.setQueryData(authKeys.navigation("lab"), {
    environmentId: "lab",
    permissions: ["cmdb.asset:read", "cmdb.asset:write", "node.agent:read", "node.agent:write"],
  });
  const router = createMemoryRouter([{ path: routePath, element }], { initialEntries: [path] });
  return render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <App>
        <QueryClientProvider client={client}>
          <ConfirmProvider>
            <RouterProvider router={router} />
          </ConfirmProvider>
        </QueryClientProvider>
      </App>
    </ConfigProvider>,
  );
}

describe("主机资产与执行节点布局和状态字典回归（DEF-FE-B2-05 / DEF-FE-B2-06 / W08）", () => {
  it("主机资产默认隐藏次要拓扑列以适配分栏右宽并可恢复，主按钮与更多菜单共存", async () => {
    vi.stubGlobal("fetch", async (url: string) => {
      const path = new URL(url, "http://local").pathname;
      if (path.endsWith("/hosts")) {
        return Response.json({
          total: 1,
          items: [{
            id: "h1",
            hostName: "app-node-01",
            address: "10.0.0.11",
            businessGroup: "核心交易",
            regionName: "华东",
            securityZoneName: "生产区",
            lifecycleStatus: "active",
            channelType: "agent",
            revision: 1,
          }],
        });
      }
      return Response.json({ items: [], total: 0 });
    });

    renderAssets("/console/env/lab/assets/hosts", "/console/env/:env/assets/hosts", <HostsPage />);
    expect(await screen.findByRole("link", { name: "app-node-01" })).toBeTruthy();
    expect(screen.getByText(msg.status.hostLifecycle.active)).toBeTruthy();
    const toolbar = within(screen.getByRole("toolbar"));
    expect(toolbar.getByRole("button", { name: msg.assets.hosts.add })).toBeTruthy();
    expect(toolbar.getByRole("button", { name: msg.assets.hosts.more })).toBeTruthy();
    expect(toolbar.getByRole("button", { name: msg.common.moreFilters })).toBeTruthy();
    fireEvent.click(toolbar.getByRole("button", { name: msg.common.moreFilters }));
    expect(await screen.findByRole("combobox", { name: msg.assets.hosts.lifecycle })).toBeTruthy();
    // 业务模块/区域/安全域默认隐藏避免分栏右宽横溢
    expect(screen.queryByRole("columnheader", { name: msg.assets.hosts.cols.module })).toBeNull();
    expect(screen.queryByRole("columnheader", { name: msg.assets.hosts.cols.region })).toBeNull();
    expect(screen.queryByRole("columnheader", { name: msg.assets.hosts.cols.zone })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: msg.common.columnSettings }));
    const colList = await screen.findByRole("list", { name: msg.common.columnSettings });
    fireEvent.click(within(colList).getByRole("checkbox", { name: msg.assets.hosts.cols.region }));
    expect(await screen.findByRole("columnheader", { name: msg.assets.hosts.cols.region })).toBeTruthy();
  });

  it("执行节点名称使用紧凑 NameLink 打开详情抽屉，状态走统一 agent 字典", async () => {
    vi.stubGlobal("fetch", async (url: string) => {
      const path = new URL(url, "http://local").pathname;
      if (path.endsWith("/nodes")) {
        return Response.json({
          items: [{
            id: "n1",
            projectId: "lab",
            name: "agent-01",
            address: "10.0.0.21",
            environment: "staging",
            status: "online",
            lastSeen: "2026-12-17T08:00:00Z",
          }],
        });
      }
      return Response.json({ items: [] });
    });

    renderAssets("/console/env/lab/assets/nodes/agents", "/console/env/:env/assets/nodes/:tab", <NodesPage />);
    const nameBtn = await screen.findByRole("button", { name: "agent-01" });
    expect(nameBtn.getAttribute("aria-pressed")).toBe("false");
    expect(screen.getByText(msg.status.agent.online)).toBeTruthy();
    fireEvent.click(nameBtn);
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("10.0.0.21")).toBeTruthy();
  });
});
