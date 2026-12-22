// 工程步骤的“上一步”“下一步”（主路-8）：生成计划后默认停在带子步骤的“部署前准备”，条件满足才能往下走。
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { deliveryKeys, type DeliveryProject } from "../../api";
import type { RawStepNode } from "../../util";
import { ProjectDetailPage } from "../ProjectDetailPage";

const reason = "尚未执行当前版本的部署前预检，不能开始部署";
const step = (key: string, options: Partial<RawStepNode> = {}): RawStepNode => ({
  key, label: key, stage: "", description: "", dataSource: "", actionHint: "", status: "done", gateSatisfied: true, ...options,
});
function project(prepare: Partial<RawStepNode>, options: Partial<DeliveryProject> = {}): DeliveryProject {
  return {
    id: "p1", envId: "lab", name: "安装示例产品", product: "demo", scenario: "deploy", scenarioLabel: "全量部署", stageCount: 4,
    status: "planned", targetVersion: "1.0.0", targetVersionId: "v1", currentStep: "prepare", createdBy: "tester", createdAt: "", updatedAt: "",
    readOnly: false, planFrozen: false, planDigest: "digest", planItems: [], allowedActions: ["plan", "replan", "next"],
    summary: {
      totalItems: 0, executableItems: 0, skippedItems: 0, succeededItems: 0, failedItems: 0, runningItems: 0, unconfirmedItems: 0,
      waivedItems: 0, checksPassed: 0, checksFailed: 0, checksPending: 0, checksUnconfigured: 0, canAccept: false,
    },
    stepTree: [
      step("scene_confirm"),
      step("prepare", { ...prepare, children: [step("version_scripts"), step("site_plan_params"), step("precheck", prepare)] }),
      step("execute", { status: "pending", children: [step("deploy_run", { status: "pending" }), step("verify", { status: "pending" })] }),
      step("accept", { status: "pending" }),
    ],
    ...options,
  };
}
const Where = () => <span data-testid="step">{useLocation().pathname.split("/").pop()}</span>;
function mount(data: DeliveryProject) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } });
  client.setQueryData(envKeys.list, []);
  client.setQueryData(authKeys.navigation("lab"), { permissions: ["delivery.project:read", "delivery.project:write", "delivery.project:execute"] });
  client.setQueryData(deliveryKeys.project("lab", "p1"), data);
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <App>
        <QueryClientProvider client={client}>
          <MemoryRouter initialEntries={["/console/env/lab/delivery/projects/p1"]}>
            <Routes>
              {["", "/:step"].map(p => <Route key={p} path={"/console/env/:env/delivery/projects/:id" + p} element={<ProjectDetailPage />} />)}
            </Routes>
            <Where />
          </MemoryRouter>
        </QueryClientProvider>
      </App>
    </ConfigProvider>,
  );
}
const button = (name: string) => screen.getByRole<HTMLButtonElement>("button", { name });
const where = () => screen.getByTestId("step").textContent;

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation(el => style(el));
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ error: { message: "没有记录", code: "NOT_FOUND" } }, { status: 404 })));
  vi.stubGlobal("EventSource", class extends EventTarget { close() {} });
});
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it("条件满足时从“部署前准备”直接到部署，不在自己的子步骤里打转", () => {
  mount(project({}));
  fireEvent.click(button("下一步"));
  expect(where()).toBe("deploy_run");
  cleanup();
  mount(project({}));
  fireEvent.click(button("上一步"));
  expect(where()).toBe("scene_confirm");
});

it("条件没满足时“下一步”不能点，旁边写原因；“上一步”照常可用", () => {
  mount(project({ status: "active", gateSatisfied: false, gateReason: reason }));
  expect(button("下一步").disabled).toBe(true);
  expect(screen.getAllByText(new RegExp(reason)).length).toBeGreaterThan(0);
  fireEvent.click(button("上一步"));
  expect(where()).toBe("scene_confirm");
});

it("工程结束后是只读回看，没满足的条件不再挡“下一步”", () => {
  mount(project({ status: "skipped", gateSatisfied: false, gateReason: "工程已放弃" }, { status: "abandoned", readOnly: true, allowedActions: [] }));
  expect(button("下一步").disabled).toBe(false);
});
