// DEF-FE-02 回归测试：核对发布/制品/配置/变更列表的列默认显隐、RowActions、创建人展示、配置对比竖排表单及变更页 Notice 内置。
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ConfigProvider } from "antd";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { msg } from "@/i18n";
import { ChangesPage } from "../pages/ChangesPage";
import { ReleasesPage } from "../pages/ReleasesPage";
import { WorkflowsPage } from "../pages/WorkflowsPage";
import L from "../catalog/messages.json";

const PERMS = [
  "env.settings:read",
  "release.release:read",
  "release.release:execute",
  "flow.workflow:read",
  "flow.workflow:write",
  "ops.record:read",
  "ops.software:write",
  "config.file:read",
  "config.file:write",
  "node.agent:read",
];

function mountRoute(path: string, element: React.ReactNode, handler: (url: URL) => Response) {
  vi.stubGlobal("fetch", vi.fn(async (input: string) => handler(new URL(input, "http://localhost"))));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(authKeys.me, {
    user: { id: "u1", name: "管理员", username: "admin", isAdmin: true, subjectType: "user" },
    platformPermissions: PERMS,
    envPermissions: PERMS,
    security: { mustChangePassword: false, passwordExpired: false, passwordExpiringSoon: false, passwordExpiresInDays: 90, mfaEnabled: false, mfaEnrollmentRequired: false },
  });
  client.setQueryData(envKeys.list, [
    { id: "lab", appId: "app-lab", name: "实施验证", class: "staging", role: "admin", defaultTarget: "east", legacyDelivery: false, selected: true },
  ]);
  client.setQueryData(authKeys.navigation("lab"), {
    environmentId: "lab",
    items: [],
    platformPermissions: PERMS,
    envPermissions: PERMS,
    permissions: PERMS,
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/*", element }], { initialEntries: [path] });
  return render(
    <ConfigProvider theme={{ token: { motion: false } }}>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </ConfigProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("DEF-FE-02：发布/制品/配置/变更列表布局与控件统一", () => {
  it("变更管理页将只读提示放入 DataTable notice，默认隐藏次要列并按状态字典显示状态", async () => {
    const { container } = mountRoute("/console/env/lab/release/changes", <ChangesPage />, (url) => {
      if (url.pathname.endsWith("/changes")) {
        return Response.json({
          items: [{
            id: "chg-1234567890abcdef",
            projectId: "lab",
            planKind: "release",
            state: "paused",
            requester: "alice",
            requesterName: "张工",
            createdAt: "2026-12-17T08:00:00Z",
            revision: 2,
            spec: { name: "订单灰度发布", application: "orders", environment: "east", artifactId: "a".repeat(32), configVersionId: "c".repeat(32), batches: [{ index: 0, nodeIds: ["n1"] }] },
          }],
        });
      }
      return Response.json({ items: [] });
    });

    expect(await screen.findByText("订单灰度发布")).toBeTruthy();
    expect(screen.getByText("批次暂停")).toBeTruthy();
    // 顶层直接是单张 DataTable 卡片（无外层冗余 Panel 嵌套），只读 Notice 位于卡片内部
    const cards = container.querySelectorAll(".ant-card");
    expect(cards).toHaveLength(1);
    const notice = screen.getByText(msg.release.changes.readOnlyNote);
    expect(cards[0]!.contains(notice)).toBe(true);
    // 次要列（变更编号/制品编号/配置修订/申请人）默认隐藏，不在默认表头出现
    const headers = [...container.querySelectorAll("thead th")].map((th) => th.textContent?.trim());
    expect(headers).toContain("变更名称");
    expect(headers).toContain("状态");
    expect(headers).not.toContain("制品编号");
    expect(headers).not.toContain("配置修订");
  });

  it("发布记录默认隐藏次要列且额外筛选收进更多筛选气泡，制品与配置行操作使用小号 RowActions 且配置对比用竖排表单", async () => {
    const { container } = mountRoute("/console/env/lab/release/releases", <ReleasesPage />, (url) => {
      if (url.pathname.endsWith("/releases")) {
        return Response.json({
          items: [{
            id: "rel-1",
            projectId: "lab",
            name: "核心发布单",
            application: "orders",
            environment: "east",
            artifactName: "orders",
            artifactVersion: "1.0.0",
            configVersionId: "c".repeat(32),
            operation: "deploy",
            nodeCount: 3,
            status: "succeeded",
            createdAt: "2026-12-17T08:00:00Z",
          }],
        });
      }
      if (url.pathname.endsWith("/artifacts")) {
        return Response.json({
          items: [{
            id: "art-1",
            projectId: "lab",
            name: "orders",
            filename: "orders-1.0.0.tar.gz",
            version: "1.0.0",
            packageFormat: "executable",
            size: 2048,
            sha256: "b".repeat(64),
            createdBy: "initial-admin",
            createdAt: "2026-12-17T08:00:00Z",
          }],
        });
      }
      if (url.pathname.endsWith("/configs")) {
        return Response.json({
          items: [{
            id: "cfg-1",
            projectId: "lab",
            name: "app.yaml",
            application: "orders",
            environment: "east",
            version: 2,
            versionId: "v".repeat(32),
          }],
        });
      }
      if (url.pathname.includes("/configs/cfg-1/versions")) {
        return Response.json({
          items: [
            { id: "cfg-1", projectId: "lab", name: "app.yaml", application: "orders", environment: "east", version: 2, versionId: "2".repeat(32), content: "port: 8081" },
            { id: "cfg-1", projectId: "lab", name: "app.yaml", application: "orders", environment: "east", version: 1, versionId: "1".repeat(32), content: "port: 8080" },
          ],
        });
      }
      return Response.json({ items: [] });
    });

    expect(await screen.findByText("核心发布单")).toBeTruthy();
    const relHeaders = [...container.querySelectorAll("thead th")].map((th) => th.textContent?.trim());
    expect(relHeaders).toContain(msg.release.releases.cols.status);
    expect(relHeaders).toContain(msg.release.releases.cols.createdAt);
    expect(relHeaders).not.toContain(msg.release.releases.cols.artifact);
    // 额外文本筛选默认收进“更多筛选”气泡
    expect(screen.getByRole("button", { name: /更多筛选/ })).toBeTruthy();

    // 切到“制品”页签：检查默认隐藏次要列与小号 RowActions
    fireEvent.click(screen.getByRole("tab", { name: L.artifacts }));
    expect(await screen.findByText("1.0.0")).toBeTruthy();
    const dlBtn = screen.getByRole("button", { name: L.download });
    expect(dlBtn.className).toContain("ant-btn-sm");
    const artHeaders = [...container.querySelectorAll("thead th")].map((th) => th.textContent?.trim());
    expect(artHeaders).not.toContain(L.digest);
    expect(artHeaders).not.toContain(L.operator);

    // 切到“配置”页签：检查小号 RowActions，打开版本对比确认采用竖排 Form
    fireEvent.click(screen.getByRole("tab", { name: L.configs }));
    expect(await screen.findByText("app.yaml")).toBeTruthy();
    const histBtn = screen.getByRole("button", { name: L.history });
    expect(histBtn.className).toContain("ant-btn-sm");
    fireEvent.click(histBtn);
    await waitFor(() => expect(document.querySelector(".ant-drawer .ant-form-vertical")).toBeTruthy());
  });

  it("编排流程页将页签与工具栏交给单层 DataTable 卡片，避免卡片体与表体套嵌纵滚", async () => {
    const { container } = mountRoute("/console/env/lab/release/workflows", <WorkflowsPage tab="runs" />, (url) => {
      if (url.pathname.endsWith("/workflows")) {
        return Response.json({ runs: [], templates: [] });
      }
      return Response.json({ items: [] });
    });

    expect(await screen.findByText(msg.release.workflows.emptyRuns)).toBeTruthy();
    const cards = container.querySelectorAll(".ant-card");
    expect(cards).toHaveLength(1);
    // 卡片体内只包含 DataTable 单一外框子元素，不出现与 DataTable 并排的独立 Toolbar 撑高卡片体
    const cardBody = cards[0]!.querySelector(".ant-card-body");
    expect(cardBody?.children).toHaveLength(1);
    expect(cardBody?.querySelector(".hi-table-card")).toBeTruthy();
  });
});
