// DEF-FE-06 回归测试：运行指标中文路由摘要、双表默认隐藏次要列避免 1280 溢出与部署形态字典展示。
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router";
import { ConfigProvider } from "antd";
import { authKeys } from "@/lib/auth";
import { formatMetricRoute, MetricsPage } from "../pages/MetricsPage";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("DEF-FE-06：运行指标路由摘要与 1280 列宽收口", () => {
  it("将常见 /api/v1 路由转为可读中文摘要", () => {
    expect(formatMetricRoute("GET /api/v1/environments/{project}/delivery/ledger")).toBe("查询 · 交付台账");
    expect(formatMetricRoute("GET /api/v1/environments/{project}/gateway/calls")).toBe("查询 · 接口调用记录");
    expect(formatMetricRoute("POST /api/v1/environments/{project}/releases")).toBe("提交 · 发布记录");
  });

  it("路由与版本分布表默认隐藏次要列、翻译部署形态且展示中文路由摘要", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: string) => {
      const url = new URL(input, "http://localhost");
      if (url.pathname.endsWith("/overview")) {
        return Response.json({ nodes: 3, online: 3, artifacts: 2, configs: 4, days: [] });
      }
      if (url.pathname.endsWith("/telemetry")) {
        return Response.json({
          timeline: [],
          routes: [{
            route: "GET /api/v1/environments/{project}/delivery/ledger",
            calls: 42,
            clientErrors: 1,
            serverErrors: 0,
            averageMs: 18,
            maxMs: 95,
          }],
        });
      }
      return Response.json({
        pendingExecutions: 0,
        runningExecutions: 0,
        maxPendingWaitSeconds: 0,
        unconfirmedCount: 0,
        manualInterventionCount: 0,
        failedPrecheckCount: 0,
        openIncidentsCount: 0,
        versionDistribution: [{
          product: "核心业务",
          serviceName: "orders",
          version: "2.1.0",
          targetKind: "host",
          instanceCount: 3,
          totalReplicas: 3,
        }],
      });
    }));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(authKeys.bootstrap, { site: { timezone: "Asia/Shanghai" } });
    client.setQueryData(authKeys.me, { user: { id: "u1", subjectType: "user" } });
    client.setQueryData(authKeys.navigation("lab"), { environmentId: "lab", permissions: ["observe.metric:read", "ops.record:read"] });

    const { container } = render(
      <ConfigProvider theme={{ token: { motion: false } }}>
        <QueryClientProvider client={client}>
          <MemoryRouter initialEntries={["/console/env/lab/monitor/metrics"]}>
            <Routes><Route path="/console/env/:env/monitor/metrics" element={<MetricsPage />} /></Routes>
          </MemoryRouter>
        </QueryClientProvider>
      </ConfigProvider>,
    );

    expect(await screen.findByText("查询 · 交付台账")).toBeTruthy();
    expect(await screen.findByText("主机")).toBeTruthy();
    const tables = container.querySelectorAll(".ant-table-wrapper");
    expect(tables.length).toBe(2);
    const routeHeaders = Array.from(tables[0].querySelectorAll("thead th")).map((th) => th.textContent?.trim());
    expect(routeHeaders).toEqual(["接口路由", "调用量", "服务端错误", "平均耗时"]);
    const versionHeaders = Array.from(tables[1].querySelectorAll("thead th")).map((th) => th.textContent?.trim());
    expect(versionHeaders).toEqual(["服务", "版本", "部署形态", "实例数"]);
  });
});
