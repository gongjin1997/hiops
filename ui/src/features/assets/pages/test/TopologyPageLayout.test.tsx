import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { ConfirmProvider } from "@/foundation";
import { Component } from "../../routes";

function mount(tab: "business" | "resource" | "rules") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.me, { user: { id: "u1", subjectType: "user" } });
  client.setQueryData(envKeys.list, [{ id: "lab", name: "测试", appId: "app-a" }]);
  client.setQueryData(authKeys.navigation("lab"), {
    environmentId: "lab",
    permissions: ["cmdb.asset:read", "cmdb.asset:write", "cmdb.region:write", "config.item:read"],
  });
  vi.stubGlobal("fetch", async (url: string) => {
    const path = new URL(url, "http://local").pathname;
    if (path.endsWith("/cmdb/topology")) {
      return Response.json({ items: [{ id: "n1", name: "核心业务", level: "business", hostIds: ["h1"], appid: "app-a" }], total: 1 });
    }
    if (path.endsWith("/master-data")) {
      return Response.json({ items: [{ id: "r1", sourceName: "华东区", sourceType: "region", code: "EAST" }], total: 1 });
    }
    if (path.endsWith("/hosts")) {
      return Response.json({ items: [{ id: "h1", hostName: "app-01", address: "192.0.2.10", channelType: "agent", lifecycleStatus: "active" }], total: 1 });
    }
    if (path.endsWith("/region-rules")) {
      return Response.json({ items: [{ id: "rule-1", name: "华东规则", priority: 10, enabled: true, cidrs: ["192.0.2.0/24"], targetRegion: "华东区", projectId: "lab" }] });
    }
    return Response.json({ items: [] });
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/assets/*", element: <Component /> }], {
    initialEntries: [`/console/env/lab/assets/topology/${tab}`],
  });
  const res = render(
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
  return res;
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("TopologyPage 布局与去框套框（DEF-FE-B2-01）", () => {
  it("业务树与资源分组由 SplitPanel 直接承接页签，不产生卡片套卡片，主机表使用 bare 变体不负边距裁切", async () => {
    const { container } = mount("business");
    await screen.findByText("app-01");
    expect(container.querySelectorAll(".ant-card")).toHaveLength(1);
    expect(container.querySelector(".ant-card .ant-card")).toBeNull();
    expect(container.querySelector(".hi-table-card")).toBeTruthy();
    expect(container.querySelector(".hi-table-inset")).toBeNull();
    expect(screen.getByRole("button", { name: "新建节点" })).toBeTruthy();
  });

  it("区域规则页签直接单卡片渲染，表格使用 bare 变体不负边距", async () => {
    const { container } = mount("rules");
    await screen.findByText("华东规则");
    expect(container.querySelectorAll(".ant-card")).toHaveLength(1);
    expect(container.querySelector(".ant-card .ant-card")).toBeNull();
    expect(container.querySelector(".hi-table-card")).toBeTruthy();
    expect(container.querySelector(".hi-table-inset")).toBeNull();
  });
});
