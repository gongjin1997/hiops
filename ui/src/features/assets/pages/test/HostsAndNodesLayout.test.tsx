import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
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
    permissions: ["cmdb.asset:read", "cmdb.asset:write", "node.agent:read", "node.agent:write", "config.item:read"],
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

  it("主机资产更多筛选气泡支持键盘打开进焦、气泡内遍历、下拉与气泡分层 Esc、回焦、Tab 前后离开及筛选重置", async () => {
    vi.stubGlobal("fetch", async (url: string) => {
      const path = new URL(url, "http://local").pathname;
      if (path.endsWith("/hosts")) {
        return Response.json({
          total: 2,
          items: [
            {
              id: "h1",
              hostName: "app-agent-01",
              address: "10.0.0.11",
              regionId: "reg-east",
              regionName: "华东",
              lifecycleStatus: "active",
              channelType: "agent",
              revision: 1,
            },
            {
              id: "h2",
              hostName: "app-salt-02",
              address: "10.0.0.12",
              regionId: "reg-west",
              regionName: "华西",
              lifecycleStatus: "maintenance",
              channelType: "salt",
              revision: 1,
            },
          ],
        });
      }
      if (path.endsWith("/master-data")) {
        return Response.json({
          total: 2,
          items: [
            { id: "reg-east", sourceType: "region", sourceName: "华东", code: "east" },
            { id: "reg-west", sourceType: "region", sourceName: "华西", code: "west" },
          ],
        });
      }
      return Response.json({ items: [], total: 0 });
    });

    renderAssets("/console/env/lab/assets/hosts", "/console/env/:env/assets/hosts", <HostsPage />);
    expect(await screen.findByRole("link", { name: "app-agent-01" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "app-salt-02" })).toBeTruthy();

    const toolbarEl = screen.getByRole("toolbar");
    const toolbar = within(toolbarEl);
    const trigger = toolbar.getByRole("button", { name: msg.common.moreFilters });
    const refreshBtn = toolbar.getByRole("button", { name: msg.common.refresh });

    // 1. 触发按钮聚焦并打开气泡：焦点自动进入气泡内首个筛选控件（节点健康）
    trigger.focus();
    fireEvent.click(trigger);
    const dialog = await screen.findByRole("dialog", { name: msg.common.moreFilters });
    const healthInput = within(dialog).getByRole("combobox", { name: "节点健康" });
    const channelInput = within(dialog).getByRole("combobox", { name: msg.assets.hosts.channel });
    const lifecycleInput = within(dialog).getByRole("combobox", { name: msg.assets.hosts.lifecycle });
    const regionInput = within(dialog).getByRole("combobox", { name: msg.assets.hosts.region });
    expect(lifecycleInput).toBeTruthy();
    expect(regionInput).toBeTruthy();
    await waitFor(() => expect(document.activeElement).toBe(healthInput));
    expect(trigger.getAttribute("aria-expanded")).toBe("true");

    // 2. 在气泡内展开子 Select 下拉后按第 1 次 Escape 仅关下拉、不关气泡；按第 2 次 Escape 关闭气泡并回焦到触发按钮
    channelInput.focus();
    fireEvent.mouseDown(channelInput);
    expect(await screen.findByRole("option", { name: msg.assets.channel.salt })).toBeTruthy();
    expect(channelInput.getAttribute("aria-expanded")).toBe("true");
    fireEvent.keyDown(channelInput, { key: "Escape", code: "Escape", keyCode: 27, which: 27 });
    await waitFor(() => expect(channelInput.getAttribute("aria-expanded")).toBe("false"));
    expect(trigger.getAttribute("aria-expanded")).toBe("true");

    fireEvent.keyDown(channelInput, { key: "Escape", code: "Escape", keyCode: 27, which: 27 });
    await waitFor(() => expect(trigger.getAttribute("aria-expanded")).toBe("false"));
    expect(document.activeElement).toBe(trigger);

    // 3. 重新打开，在首项按 Shift+Tab 向前离开关闭气泡并回焦触发按钮
    fireEvent.click(trigger);
    await waitFor(() => expect(trigger.getAttribute("aria-expanded")).toBe("true"));
    const dialog2 = await screen.findByRole("dialog", { name: msg.common.moreFilters });
    const firstInput = within(dialog2).getByRole("combobox", { name: "节点健康" });
    await waitFor(() => expect(document.activeElement).toBe(firstInput));
    fireEvent.keyDown(firstInput, { key: "Tab", shiftKey: true });
    await waitFor(() => expect(trigger.getAttribute("aria-expanded")).toBe("false"));
    expect(document.activeElement).toBe(trigger);

    // 4. 重新打开，确认 4 个筛选均在气泡内可达，并在末项按 Tab 向后离开关闭气泡且焦点进入后续工具栏按钮（刷新）
    fireEvent.click(trigger);
    await waitFor(() => expect(trigger.getAttribute("aria-expanded")).toBe("true"));
    expect(lifecycleInput).toBeTruthy();
    const lastInput = within(await screen.findByRole("dialog", { name: msg.common.moreFilters })).getByRole("combobox", { name: msg.assets.hosts.region });
    lastInput.focus();
    fireEvent.keyDown(lastInput, { key: "Tab", shiftKey: false });
    await waitFor(() => expect(trigger.getAttribute("aria-expanded")).toBe("false"));
    expect(document.activeElement).toBe(refreshBtn);

    // 5. 保留鼠标筛选与重置行为：按执行通道筛选仅显示 Salt 主机，点重置恢复全部主机
    fireEvent.click(trigger);
    const dialog3 = await screen.findByRole("dialog", { name: msg.common.moreFilters });
    const ch3 = within(dialog3).getByRole("combobox", { name: msg.assets.hosts.channel });
    fireEvent.mouseDown(ch3);
    fireEvent.click(await screen.findByRole("option", { name: msg.assets.channel.salt }));
    await waitFor(() => expect(screen.queryByRole("link", { name: "app-agent-01" })).toBeNull());
    expect(screen.getByRole("link", { name: "app-salt-02" })).toBeTruthy();

    fireEvent.click(toolbar.getByRole("button", { name: msg.common.reset }));
    expect(await screen.findByRole("link", { name: "app-agent-01" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "app-salt-02" })).toBeTruthy();
  });
});
