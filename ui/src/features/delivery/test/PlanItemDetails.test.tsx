import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { MemoryRouter, Route, Routes } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { deliveryKeys, type DeliveryPlan, type DeliveryProject, type PlanItem } from "../api";
import { ProjectDetailPage } from "../pages/ProjectDetailPage";
import { RequirePerm } from "@/foundation";

function item(seq: number, fields: Partial<PlanItem> = {}): PlanItem {
  return {
    id: "line-" + seq,
    envId: "lab",
    projectId: "p1",
    seq,
    tier: "M2",
    serviceName: "web",
    targetKind: "host",
    targetKey: "node-" + seq,
    action: "upgrade",
    deployMode: "template",
    templateRef: "template-name",
    replicas: 1,
    toVersion: "product-version",
    waived: false,
    attemptCount: 0,
    durationMs: 0,
    executionStatus: "pending",
    checkStatus: "pending",
    ...fields,
  };
}

function preview(planItems: DeliveryPlan["items"], permissions = ["delivery.project:read"]) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } });
  client.setQueryData(envKeys.list, [{ id: "lab", name: "演示" }]);
  client.setQueryData(authKeys.navigation("lab"), { environmentId: "lab", permissions });
  const project: DeliveryProject = {
    id: "p1",
    envId: "lab",
    name: "历史工程",
    product: "demo",
    scenario: "upgrade",
    scenarioLabel: "升级",
    stageCount: 1,
    status: "accepted",
    targetVersion: "product-version",
    targetVersionId: "v1",
    currentStep: "precheck",
    createdBy: "tester",
    createdAt: "",
    updatedAt: "",
    readOnly: true,
    planFrozen: true,
    planDigest: "project-digest",
    planItems,
    allowedActions: [],
    stepTree: [
      {
        key: "precheck",
        label: "升级前检查",
        stage: "",
        description: "",
        dataSource: "",
        actionHint: "",
        status: "done",
        gateSatisfied: true,
      },
    ],
  };
  client.setQueryData(deliveryKeys.project("lab", "p1"), project);
  render(
    <ConfigProvider theme={{ token: { motion: false } }}>
      <App>
        <QueryClientProvider client={client}>
          <MemoryRouter initialEntries={["/console/env/lab/delivery/projects/p1/precheck"]}>
            <Routes>
              <Route
                path="/console/env/:env/delivery/projects/:id/:step"
                element={
                  <RequirePerm any={["delivery.project:read"]}>
                    <ProjectDetailPage />
                  </RequirePerm>
                }
              />
            </Routes>
          </MemoryRouter>
        </QueryClientProvider>
      </App>
    </ConfigProvider>,
  );
}
function expand(n: number) {
  const label = " · " + n + " · web · node-" + n;
  fireEvent.click(screen.getByRole("button", { name: "展开计划明细" + label }));
  return within(screen.getByRole("group", { name: "计划明细" + label }));
}

// 计划明细按行分组展示标签和值。摘要和资源可以同时缺失，按标签核对各自的值。
function field(detail: ReturnType<typeof expand>, label: string) {
  const header = detail.getByRole("columnheader", { name: label }) as HTMLTableCellElement;
  const values = header.closest("tr")?.nextElementSibling as HTMLTableRowElement;
  return values.cells[header.cellIndex].textContent;
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
  vi.stubGlobal("fetch", vi.fn());
});
afterEach(() => {
  cleanup();
  const requests = vi.mocked(fetch).mock.calls;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  expect(requests).toEqual([]);
});

describe("冻结工程逐行查看计划快照", () => {
  it("同一服务不同目标保留依赖、各自的模板版本及完整摘要，跨工程和跨环境项不显示", () => {
    preview([
      item(1, { templateVersion: "1.2.0", artifactDigest: "a".repeat(64), dependsOn: ["gateway"] }),
      item(2, { templateVersion: "2.0", artifactDigest: "sha256:abc" }),
      item(3, { envId: "other" }),
      item(4, { projectId: "other" }),
    ]);
    expect(screen.getAllByRole("button", { name: /展开计划明细/ })).toHaveLength(2);
    // 前置依赖不占表格的列，在展开的计划明细里
    expect(screen.queryByText("gateway")).toBeNull();
    const first = expand(1);
    expect(first.getByText("gateway")).toBeTruthy();
    expect(first.getByText("1.2.0")).toBeTruthy();
    expect(first.getByText(/^a+…a+$/)).toBeTruthy();
    expect(first.getByText("不适用")).toBeTruthy();
    const next = expand(2);
    expect(next.getByText("sha256:abc")).toBeTruthy();
    expect(next.getByText("2.0")).toBeTruthy();
    expect(first.queryByText("2.0")).toBeNull();
  });
  it("容器区分同源摘要、不同摘要与单项缺失，不互相补值", () => {
    const container = { deployMode: "container", targetKind: "container", templateRef: undefined };
    preview([
      item(1, { ...container, artifactDigest: "same", renderDigest: "same" }),
      item(2, { ...container, artifactDigest: "bundle", renderDigest: "manifest" }),
      item(3, { ...container, renderDigest: "only" }),
    ]);
    const first = expand(1);
    expect(first.getAllByText("same")).toHaveLength(2);
    expect(first.getByText(/同一次渲染/)).toBeTruthy();
    expect(first.getByText("不适用")).toBeTruthy();
    const second = expand(2);
    expect(second.getByText("bundle")).toBeTruthy();
    expect(second.getByText("manifest")).toBeTruthy();
    expect(second.queryByText(/同一次渲染/)).toBeNull();
    const third = expand(3);
    expect(third.getAllByText("only")).toHaveLength(1);
    expect(field(third, "制品摘要")).toBe("未知");
    expect(field(third, "容器渲染摘要")).toBe("only");
  });
  it("旧行、空白与明确不适用分开，模板引用、目标版本和总摘要不回填", () => {
    preview([
      item(1, { templateVersion: "  ", toVersion: "line-version" }),
      item(2, { deployMode: "release", templateRef: undefined, toVersion: "" }),
      item(3, { targetKind: "container", deployMode: "container", templateRef: undefined, artifactDigest: "older" }),
    ]);
    const legacy = expand(1);
    expect(field(legacy, "模板版本")).toBe("未知");
    expect(field(legacy, "制品摘要")).toBe("未知");
    expect(field(legacy, "产品版本")).toBe("line-version");
    expect(field(legacy, "计划规格")).toBe("未知");
    expect(field(legacy, "总配额")).toBe("未知");
    expect(legacy.queryByText(/template-name|product-version|project-digest/)).toBeNull();
    const release = expand(2);
    expect(release.getAllByText("不适用")).toHaveLength(2);
    expect(field(release, "产品版本")).toBe("未知");
    expect(release.queryByText("product-version")).toBeNull();
    expect(field(expand(3), "容器渲染摘要")).toBe("未知");
  });
  it("没有计划时保持原空态", () => {
    preview([]);
    expect(screen.getByText("还没有生成计划")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /展开计划明细/ })).toBeNull();
  });
  it("无读取权限时已有缓存也不可见", () => {
    preview([item(1)], []);
    expect(screen.queryByText("计划预览")).toBeNull();
    expect(screen.getByRole("button", { name: "回到运维总览" })).toBeTruthy();
  });
});
