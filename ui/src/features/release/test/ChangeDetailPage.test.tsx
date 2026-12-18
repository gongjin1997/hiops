// DEF-FE-05 回归测试：历史变更详情严格只读、计划类型中文化、去除批次框套框与 32 位编号短显。
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ConfigProvider } from "antd";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { statusOf } from "@/lib/status";
import { ChangeDetailPage } from "../pages/ChangeDetailPage";
import M from "../changeHistory/messages.json";

const PERMS = ["env.settings:read", "release.release:read", "release.release:execute", "release.change:read"];
const CHANGE_ID = "c1111111222222223333333344444444";
const ARTIFACT_ID = "a1111111222222223333333344444444";
const CONFIG_ID = "f1111111222222223333333344444444";
const RELEASE_ID = "r1111111222222223333333344444444";
const NODE_ID_1 = "n1111111222222223333333344444444";
const NODE_ID_2 = "n2222222333333334444444455555555";
const NODE_ID_3 = "n3333333444444445555555566666666";
const TASK_ID_1 = "t1111111222222223333333344444444";
const TASK_ID_2 = "t2222222333333334444444455555555";

const detailFixture = {
  projectId: "lab",
  plan: {
    id: CHANGE_ID,
    projectId: "lab",
    requester: "u-1",
    requesterName: "王五",
    state: "accepted",
    revision: 3,
    nextBatch: 2,
    planKind: "release",
    createdAt: "2026-12-17T08:00:00Z",
    spec: {
      name: "订单服务十二月变更",
      application: "orders",
      environment: "production",
      artifactId: ARTIFACT_ID,
      configVersionId: CONFIG_ID,
      rationale: "修复结账并发超时",
      acceptance: "错误率低于万分之一",
      batches: [[NODE_ID_1, NODE_ID_2], [NODE_ID_3]],
    },
  },
  batches: [{ index: 0, releaseId: RELEASE_ID, state: "failed", projectId: "lab" }],
  history: [
    { action: "submit", revision: 1, actor: "王五", reason: "提交计划", at: "2026-12-17T08:01:00Z", projectId: "lab" },
    { action: "approve", revision: 2, actor: "赵六", reason: "核对通过", at: "2026-12-17T08:05:00Z", projectId: "lab" },
  ],
};

const releaseFixture = {
  id: RELEASE_ID,
  projectId: "lab",
  application: "orders",
  environment: "production",
  artifactId: ARTIFACT_ID,
  configVersionId: CONFIG_ID,
  status: "failed",
  createdAt: "2026-12-17T08:10:00Z",
  nodes: [
    { id: TASK_ID_1, releaseId: RELEASE_ID, projectId: "lab", nodeId: NODE_ID_1, nodeName: "app-01", status: "succeeded", updatedAt: "2026-12-17T08:12:00Z", message: "安装成功" },
    { id: TASK_ID_2, releaseId: RELEASE_ID, projectId: "lab", nodeId: NODE_ID_2, nodeName: "app-02", status: "failed", resultUncertain: true, updatedAt: "2026-12-17T08:13:00Z", message: "上报超时" },
  ],
  events: [
    { seq: "1", releaseId: RELEASE_ID, projectId: "lab", taskId: TASK_ID_1, nodeId: NODE_ID_1, kind: "task.succeeded", status: "succeeded", message: "完成安装", createdAt: "2026-12-17T08:12:00Z" },
  ],
};

function mount(stage = "") {
  const fetchSpy = vi.fn(async (input: string) => {
    const url = new URL(input, "http://localhost");
    if (url.pathname.endsWith(`/changes/${CHANGE_ID}`)) return Response.json(detailFixture);
    if (url.pathname.endsWith(`/releases/${RELEASE_ID}`)) return Response.json(releaseFixture);
    return Response.json({ items: [] });
  });
  vi.stubGlobal("fetch", fetchSpy);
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
  const suffix = stage ? `?stage=${stage}` : "";
  const router = createMemoryRouter([{ path: "/console/env/:env/release/changes/:id", element: <ChangeDetailPage /> }], {
    initialEntries: [`/console/env/lab/release/changes/${CHANGE_ID}${suffix}`],
  });
  return {
    fetchSpy,
    ...render(
      <ConfigProvider theme={{ token: { motion: false } }}>
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </ConfigProvider>,
    ),
  };
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("DEF-FE-05：历史变更详情只读、计划类型中文化、去框套框与短编号", () => {
  it("提交阶段中文显示计划类型、短显 32 位编号且保持严格只读（无写操作按钮）", async () => {
    const { container } = mount();

    expect(await screen.findByText(M.planKinds.release)).toBeTruthy();
    expect(container.textContent).not.toContain(CHANGE_ID);
    expect(container.textContent).not.toContain(ARTIFACT_ID);
    expect(container.textContent).not.toContain(CONFIG_ID);
    const buttons = Array.from(container.querySelectorAll("button"));
    expect(buttons.every(b => !/(批准|退回|审批|取消|执行|新建|回滚)/.test(b.textContent ?? ""))).toBe(true);
  });

  it("批次阶段去除框套框、短显 32 位编号并正确展示结果待确认与无关联批次提示", async () => {
    const first = mount("batch-1");
    expect(await screen.findByText("app-01")).toBeTruthy();
    expect(screen.getByText(statusOf("release", "uncertain").label)).toBeTruthy();
    expect(first.container.querySelector('[class*="box"]')).toBeNull();
    expect(first.container.textContent).not.toContain(RELEASE_ID);
    expect(first.container.textContent).not.toContain(NODE_ID_1);
    expect(first.container.textContent).not.toContain(TASK_ID_1);

    cleanup();
    const second = mount("batch-2");
    expect(await screen.findByText(M.none)).toBeTruthy();
    expect(second.container.textContent).not.toContain(NODE_ID_3);
  });
});
