// P5-26 回归测试（DEF-P5-26-NODES-SALT-HORIZ-01）：执行节点 Salt 三个子页签在零内边距 Panel 内均使用 bare 表格与纵向弹盒容器，消除负外边距横溢与嵌套纵滚。
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { App, ConfigProvider } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { msg } from "@/i18n";
import { authKeys } from "@/lib/auth";
import { Panel } from "@/foundation";
import { NodesSaltSection } from "../NodesSaltInspectSection";

const S = msg.assets.nodes.salt;

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("P5-26 执行节点 Salt 三子页签布局回归", () => {
  it("主控、Minion 归属、受管文件均使用 variant=bare 且置于单一纵向弹盒容器内，无 inset 负外边距", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    const perms = ["node.agent:read", "node.agent:write", "cmdb.asset:read", "cmdb.asset:write"];
    qc.setQueryData(authKeys.navigation("lab"), { environmentId: "lab", permissions: perms, envPermissions: perms });

    vi.stubGlobal("fetch", vi.fn(async (input: string) => {
      const url = new URL(input, "http://localhost");
      if (url.pathname.endsWith("/salt/masters")) {
        return Response.json({
          items: [{ id: 1, endpoint: "https://salt-ok.invalid:8000", address: "192.0.2.1", username: "saltapi", status: "ok", running: "ok", updatedAt: "2026-12-18T02:00:00Z" }],
          total: 1,
        });
      }
      if (url.pathname.endsWith("/salt/bindings")) {
        return Response.json({
          items: [{ assetId: "a1", hostName: "app-01", hostIp: "192.0.2.10", masterId: 1, masterIp: "192.0.2.1", minionId: "minion-01", updatedAt: "2026-12-18T02:00:00Z" }],
          total: 1,
        });
      }
      if (url.pathname.endsWith("/salt/managed-files")) {
        return Response.json({
          items: [{ assetId: "a1", source: "salt://app.conf", destination: "/opt/hiops/files/app.conf", sha256: "a".repeat(64), ruleVersion: 1 }],
          total: 1,
        });
      }
      return Response.json({ items: [], total: 0 });
    }));

    const router = createMemoryRouter([{
      path: "/",
      element: (
        <Panel padding="none">
          <NodesSaltSection env="lab" />
        </Panel>
      ),
    }]);

    render(
      <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
        <App>
          <QueryClientProvider client={qc}>
            <RouterProvider router={router} />
          </QueryClientProvider>
        </App>
      </ConfigProvider>,
    );

    const assertBareLayout = async (markerText: string) => {
      await screen.findByText(markerText);
      const cardBody = document.querySelector(".ant-card-body") as HTMLElement;
      expect(cardBody).toBeTruthy();
      expect(cardBody.children).toHaveLength(1);
      const wrapper = cardBody.firstElementChild as HTMLElement;
      expect(wrapper.className).toMatch(/saltBody/);
      const tableWrap = wrapper.querySelector(".hi-table-card") as HTMLElement;
      expect(tableWrap).toBeTruthy();
      const frame = tableWrap.parentElement as HTMLElement;
      expect(frame.className).toMatch(/fill/);
      expect(frame.className).not.toMatch(/inset/);
    };

    // 1. 主控（同时确认 W08 状态字典仍生效）
    await assertBareLayout("https://salt-ok.invalid:8000");
    expect(screen.getByText(msg.status.saltMaster.ok)).toBeTruthy();

    // 2. Minion 归属
    fireEvent.click(screen.getByRole("tab", { name: S.tabs.bindings }));
    await assertBareLayout("minion-01");

    // 3. 受管文件
    fireEvent.click(screen.getByRole("tab", { name: S.tabs.files }));
    await assertBareLayout("/opt/hiops/files/app.conf");
    await waitFor(() => expect(document.querySelector(".hi-table-card")).toBeTruthy());
  });
});
