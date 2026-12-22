import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { App, ConfigProvider } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { authKeys } from "@/lib/auth";
import { api } from "@/lib/request/client";
import { ApiError } from "@/lib/request/errors";
import { assetKeys } from "../../api";
import { NodesSaltSection } from "../NodesSaltInspectSection";
import { ConfirmProvider } from "@/foundation";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("P5-24 G05 Salt 管理抽屉 422 字段定位", () => {
  it("Salt 主控新增遇到 422 时将 endpoint 错误标到输入框下并保留草稿", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } } });
    const perms = ["node.agent:read", "node.agent:write", "node.salt:write", "cmdb.asset:read", "cmdb.asset:write"];
    qc.setQueryData(authKeys.me, { user: { id: "u1", isAdmin: true } });
    qc.setQueryData(authKeys.navigation("main"), { environmentId: "main", permissions: perms, platformPermissions: [], envPermissions: perms });
    qc.setQueryData(assetKeys.saltMasters("main"), []);
    qc.setQueryData(assetKeys.saltBindings("main"), []);
    qc.setQueryData(assetKeys.saltFiles("main"), []);

    const post = vi.spyOn(api, "post").mockRejectedValue(
      new ApiError(422, "主控地址不合法", "VALIDATION_FAILED", {
        fields: [{ field: "endpoint", message: "Salt 主控地址必须以 https:// 开头" }],
      }),
    );

    render(
      <ConfigProvider button={{ autoInsertSpace: false }} theme={{ token: { motion: false } }}>
        <App>
          <MemoryRouter>
            <QueryClientProvider client={qc}>
              <ConfirmProvider>
                <NodesSaltSection env="main" section="masters" />
              </ConfirmProvider>
            </QueryClientProvider>
          </MemoryRouter>
        </App>
      </ConfigProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: "登记主控" }));
    const endpoint = await waitFor(() => {
      const el = document.getElementById("endpoint") as HTMLInputElement | null;
      expect(el).not.toBeNull();
      return el!;
    });
    const address = document.getElementById("address") as HTMLInputElement;
    const username = document.getElementById("username") as HTMLInputElement;
    const password = document.getElementById("password") as HTMLInputElement;

    fireEvent.change(endpoint, { target: { value: "http://salt.invalid:8000" } });
    fireEvent.change(address, { target: { value: "10.0.0.8" } });
    fireEvent.change(username, { target: { value: "saltops" } });
    fireEvent.change(password, { target: { value: "test-secret-123" } });

    const buttons = screen.getAllByRole("button", { name: "登记主控" });
    fireEvent.click(buttons[buttons.length - 1]);

    await waitFor(() => expect(post).toHaveBeenCalledTimes(1));
    await waitFor(() => {
      const explain = document.querySelector(".ant-form-item-explain-error");
      expect(explain?.textContent).toContain("Salt 主控地址必须以 https:// 开头");
    });
    expect(endpoint.value).toBe("http://salt.invalid:8000");
    expect(address.value).toBe("10.0.0.8");
  });
});
