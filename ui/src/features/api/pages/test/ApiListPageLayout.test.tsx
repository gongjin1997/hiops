import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { msg } from "@/i18n";
import { ConfirmProvider } from "@/foundation";
import { ApiListPage } from "../ApiListPage";

afterEach(() => {
  cleanup();
  window.localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function mountList(upstreams: object[] = [{ id: "u1", alias: "orders-svc", name: "订单上游" }]) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  client.setQueryData(authKeys.me, { user: { id: "u1", name: "平台管理员", isAdmin: true } });
  client.setQueryData(envKeys.list, [{ id: "lab", appId: "app-lab", name: "实施验证", class: "staging" }]);
  client.setQueryData(authKeys.navigation("lab"), {
    environmentId: "lab",
    permissions: ["gateway.rule:read", "gateway.rule:write"],
  });
  vi.stubGlobal("fetch", async (url: string) => {
    const path = new URL(url, "http://local").pathname;
    if (path.endsWith("/gateway/rules")) {
      return Response.json({
        total: 1,
        items: [{
          id: "r1",
          revision: 1,
          name: "查询订单状态",
          appId: "orders-app",
          method: "GET",
          path: "/orders/status",
          upstreamAlias: "orders-svc",
          enabled: true,
          default: false,
          isLimit: true,
          perMinute: 60,
          needAuthorize: true,
          tags: ["core"],
          updatedAt: "2026-12-17T08:00:00Z",
        }],
      });
    }
    if (path.endsWith("/gateway/upstreams")) {
      return Response.json({ items: upstreams });
    }
    return Response.json({ items: [] });
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/api/apis", element: <ApiListPage /> }], {
    initialEntries: ["/console/env/lab/api/apis"],
  });
  render(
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

describe("ApiListPage 默认列精简与可恢复列（DEF-FE-B2-03）", () => {
  it("默认仅显示核心列适配 1280 分栏右宽，次要列可通过列设置恢复", async () => {
    mountList();

    expect(await screen.findByRole("link", { name: "查询订单状态" })).toBeTruthy();
    // 核心列默认可见
    expect(screen.getByRole("columnheader", { name: msg.api.rules.cols.method })).toBeTruthy();
    expect(screen.getByRole("columnheader", { name: msg.api.rules.cols.path })).toBeTruthy();
    expect(screen.getByRole("columnheader", { name: msg.api.rules.cols.status })).toBeTruthy();
    // 次要列默认隐藏避免 1280/1920 横溢
    expect(screen.queryByRole("columnheader", { name: msg.api.rules.cols.limit })).toBeNull();
    expect(screen.queryByRole("columnheader", { name: msg.api.rules.cols.auth })).toBeNull();
    expect(screen.queryByRole("columnheader", { name: msg.api.rules.cols.updatedAt })).toBeNull();
    // 列设置可恢复限流列
    fireEvent.click(screen.getByRole("button", { name: msg.common.columnSettings }));
    const colList = await screen.findByRole("list", { name: msg.common.columnSettings });
    fireEvent.click(within(colList).getByRole("checkbox", { name: msg.api.rules.cols.limit }));
    expect(await screen.findByRole("columnheader", { name: msg.api.rules.cols.limit })).toBeTruthy();
  });

  it("还没有上游服务时，新建抽屉里给出去登记的链接", async () => {
    mountList([]);
    fireEvent.click(await screen.findByRole("button", { name: /新建接口/ }));
    const drawer = await screen.findByRole("dialog");
    const link = await within(drawer).findByRole("link", { name: "去登记上游服务" });
    expect(link.getAttribute("href")).toBe("/console/env/lab/api/upstreams");
  });
});
