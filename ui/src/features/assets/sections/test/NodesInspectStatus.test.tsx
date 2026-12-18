// W08 回归测试：登记概况里 Go Agent 节点状态统一从 @/lib/status 状态字典取色，并完整翻译全部状态与未知态。
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { msg } from "@/i18n";
import { authKeys } from "@/lib/auth";
import { NodesInspectionSection } from "../NodesSaltInspectSection";
import I from "../inspection.json";
import H from "../../inspection/messages.json";

const INS = msg.assets.nodes.inspection;

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("W08 节点巡检在线状态字典回归", () => {
  it("登记概况的节点状态表按状态字典渲染状态点与译文，未知态不透出英文原码且不产生字典告警", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    const perms = ["node.agent:read", "node.inspect:execute"];
    qc.setQueryData(authKeys.me, { user: { id: "u1", subjectType: "user" } });
    qc.setQueryData(authKeys.navigation("lab"), { environmentId: "lab", permissions: perms, envPermissions: perms });

    const findings = [
      { nodeId: "n1", name: "node-online", address: "192.0.2.1", targetEnvironment: "staging", status: "online", detail: "心跳正常" },
      { nodeId: "n2", name: "node-offline", address: "192.0.2.2", targetEnvironment: "staging", status: "offline", detail: "心跳超时" },
      { nodeId: "n3", name: "node-disabled", address: "192.0.2.3", targetEnvironment: "staging", status: "disabled", detail: "节点已停用" },
      { nodeId: "n4", name: "node-retired", address: "192.0.2.4", targetEnvironment: "staging", status: "retired", detail: "节点已退服" },
      { nodeId: "n5", name: "node-weird", address: "192.0.2.5", targetEnvironment: "staging", status: "unexpected_raw_code", detail: "其他状态" },
    ];

    vi.stubGlobal("fetch", vi.fn(async () => Response.json({
      envId: "lab",
      totalNodes: findings.length,
      onlineNodes: 1,
      saltMasters: 0,
      saltBindings: 0,
      managedFiles: 0,
      inspectedAt: "2026-12-18T02:00:00Z",
      nodeFindings: findings,
      masterFindings: [],
    })));

    const router = createMemoryRouter([{ path: "/", element: <NodesInspectionSection env="lab" /> }]);
    render(
      <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
        <App>
          <QueryClientProvider client={qc}>
            <RouterProvider router={router} />
          </QueryClientProvider>
        </App>
      </ConfigProvider>,
    );

    // 登记概况在只读抽屉里：先打开抽屉，再显式发起
    fireEvent.click(await screen.findByRole("button", { name: H.overview }));
    const drawer = await screen.findByRole("dialog");
    fireEvent.click(within(drawer).getByRole("button", { name: INS.start }));
    await within(drawer).findByText("node-online");

    const checkRow = (name: string, expectedLabel: string, expectedDotClass: string) => {
      const row = within(drawer).getByText(name).closest("tr") as HTMLElement;
      expect(row).toBeTruthy();
      expect(within(row).getByText(expectedLabel)).toBeTruthy();
      expect(row.querySelector(`.ant-badge-status-dot.${expectedDotClass}`)).toBeTruthy();
    };

    checkRow("node-online", INS.status.online!, "ant-badge-status-success");
    checkRow("node-offline", INS.status.offline!, "ant-badge-status-error");
    checkRow("node-disabled", INS.status.disabled!, "ant-badge-status-default");
    checkRow("node-retired", INS.status.retired!, "ant-badge-status-default");
    checkRow("node-weird", I.unknown, "ant-badge-status-default");
    expect(document.body.textContent).not.toContain("unexpected_raw_code");

    // 一行已写全名称、地址、部署目标、状态和说明，不再叠一层节点详情抽屉
    expect(screen.getAllByRole("dialog")).toHaveLength(1);
    expect(within(drawer).getByText("心跳超时")).toBeTruthy();

    const statusWarnings = warn.mock.calls.filter((args) => String(args[0]).includes("[status]"));
    expect(statusWarnings).toHaveLength(0);
  });
});
