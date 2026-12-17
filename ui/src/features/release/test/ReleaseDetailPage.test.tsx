// DEF-FE-03 回归测试：终态发布停 SSE 但保留历史与节点筛选、非终态按最新 seq 续读且转终态自动断开、日志本地化与去框套框。
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ConfigProvider } from "antd";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import * as streamMod from "@/lib/request/stream";
import { releaseKeys } from "../api";
import { ReleaseDetailPage } from "../pages/ReleaseDetailPage";
import L from "../catalog/messages.json";

const PERMS = ["env.settings:read", "release.release:read", "release.release:execute", "ops.record:read", "config.file:read", "node.agent:read"];
const NODE_ID = "2cb87f83367740119999000011112222";
const TASK_ID = "88887777666655554444333322221111";

function releaseData(status: string, extraEvents: object[] = []) {
  return {
    id: "rel-1",
    projectId: "lab",
    name: "订单服务回滚",
    application: "orders",
    environment: "east",
    artifactName: "orders",
    artifactVersion: "1.0.0",
    configVersionId: "c".repeat(32),
    operation: "rollback",
    nodeCount: 1,
    status,
    createdAt: "2026-12-17T08:00:00Z",
    nodes: [{
      id: TASK_ID,
      releaseId: "rel-1",
      projectId: "lab",
      nodeId: NODE_ID,
      nodeName: "impl-ecs-02",
      status: status === "succeeded" ? "succeeded" : "running",
      progress: status === "succeeded" ? 100 : 40,
      attempt: 1,
      updatedAt: "2026-12-17T08:01:00Z",
    }],
    events: [
      { seq: "1", kind: "rollback", status: "queued", progress: 0, message: "发布已进入节点队列", createdAt: "2026-12-17T08:00:01Z" },
      { seq: "2", taskId: TASK_ID, nodeId: NODE_ID, kind: "task.claimed", status: "running", progress: 0, message: "节点已领取任务", createdAt: "2026-12-17T08:00:05Z" },
      ...extraEvents,
    ],
  };
}

function mount(status: string) {
  let current = releaseData(status);
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, "http://localhost");
    if (url.pathname.endsWith("/releases/rel-1")) return Response.json(current);
    return Response.json({ items: [] });
  }));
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
  const router = createMemoryRouter([{ path: "/console/env/:env/release/releases/:id", element: <ReleaseDetailPage /> }], {
    initialEntries: ["/console/env/lab/release/releases/rel-1"],
  });
  const rendered = render(
    <ConfigProvider theme={{ token: { motion: false } }}>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </ConfigProvider>,
  );
  return {
    ...rendered,
    client,
    setStatus: (nextStatus: string, extraEvents: object[] = []) => {
      current = releaseData(nextStatus, extraEvents);
      return client.invalidateQueries({ queryKey: releaseKeys.release("lab", "rel-1") });
    },
  };
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("DEF-FE-03：发布详情终态停 SSE、续读游标、节点标识与日志本地化", () => {
  it("终态发布不建立 SSE 连接，保留历史日志本地化展示、节点筛选与去框套框", async () => {
    const openSpy = vi.spyOn(streamMod, "openStream").mockImplementation(() => () => {});
    const { container } = mount("succeeded");

    expect(await screen.findByText("订单服务回滚")).toBeTruthy();
    // 终态不发起 SSE，也不显示“正在接收事件”
    expect(openSpy).not.toHaveBeenCalled();
    expect(screen.queryByText(L.live)).toBeNull();

    // 日志已本地化且用节点名替代 32 位 ID，不出现英文码与 32 位十六进制 ID
    const logRegion = screen.getByRole("log");
    expect(logRegion.textContent).toContain("回滚 · 排队中");
    expect(logRegion.textContent).toContain("节点领取 · 执行中");
    expect(logRegion.textContent).toContain("(impl-ecs-02)");
    expect(logRegion.textContent).not.toContain("rollback/queued");
    expect(logRegion.textContent).not.toContain(NODE_ID);

    // LogViewer 在 Panel 内不带 bordered 类（去框套框 D39）
    expect(logRegion.parentElement?.className ?? "").not.toContain("bordered");
    // 左侧分栏采用宽栏（480px）避免节点表横向溢出
    expect((container.querySelector(".ant-splitter-panel") as HTMLElement | null)?.style.flexBasis).toBe("480px");

    // 节点表格仅显示可读节点名，点节点按节点筛选事件后仍能切回全部事件
    fireEvent.click(screen.getByRole("button", { name: "impl-ecs-02" }));
    await waitFor(() => expect(screen.getByRole("log").textContent).not.toContain("发布已进入节点队列"));
    expect(screen.getByRole("log").textContent).toContain("节点已领取任务");
    fireEvent.click(screen.getByRole("button", { name: "全部事件" }));
    await waitFor(() => expect(screen.getByRole("log").textContent).toContain("发布已进入节点队列"));
  });

  it("非终态发布从快照最大 seq 续读 SSE，收到实时事件并在转为终态后自动关闭流且保留历史", async () => {
    const closeSpy = vi.fn();
    let capturedOpts: Parameters<typeof streamMod.openStream>[1] | undefined;
    const openSpy = vi.spyOn(streamMod, "openStream").mockImplementation((_path, opts) => {
      capturedOpts = opts;
      return closeSpy;
    });

    const { setStatus } = mount("running");
    expect(await screen.findByText("订单服务回滚")).toBeTruthy();

    await waitFor(() => expect(openSpy).toHaveBeenCalledTimes(1));
    // 必须从快照最大 seq="2" 续读，而不是从 "0" 重拉
    expect(capturedOpts?.query).toEqual({ stream: 1, after: "2" });

    act(() => {
      capturedOpts?.onOpen?.();
      capturedOpts?.onEvent?.({
        type: "progress",
        id: "3",
        data: {
          seq: "3",
          releaseId: "rel-1",
          projectId: "lab",
          taskId: TASK_ID,
          nodeId: NODE_ID,
          kind: "task.succeeded",
          status: "succeeded",
          progress: 100,
          message: "节点安装完成",
          createdAt: "2026-12-17T08:02:00Z",
        },
      });
    });

    expect(await screen.findByText(L.live)).toBeTruthy();
    expect(screen.getByRole("log").textContent).toContain("节点完成 · 成功 100%");
    expect(screen.getByRole("log").textContent).toContain("节点安装完成");

    // 转为终态 succeeded 后，自动断开 SSE、清除“正在接收事件”，且已收流事件继续保留
    await act(async () => {
      await setStatus("succeeded");
    });
    await waitFor(() => expect(closeSpy).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.queryByText(L.live)).toBeNull());
    expect(screen.getByRole("log").textContent).toContain("节点安装完成");
    expect(openSpy).toHaveBeenCalledTimes(1);
  });
});
