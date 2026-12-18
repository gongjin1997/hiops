import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { App, ConfigProvider } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { authKeys } from "@/lib/auth";
import { ApiError } from "@/lib/request/errors";
import { adminApi, adminKeys } from "../api";
import { EnvTargetsSection } from "../sections/EnvTargetsAppsSection";
import { IntegrationsSaltSection } from "../sections/IntegrationsPlatformSection";
import { IntegrationsSecuritySection } from "../sections/IntegrationsSecurityRuntimeSection";
import { ConfirmProvider } from "@/foundation";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function renderWithProviders(ui: React.ReactElement, client: QueryClient) {
  return render(
    <ConfigProvider button={{ autoInsertSpace: false }} theme={{ token: { motion: false } }}>
      <App>
        <MemoryRouter>
          <QueryClientProvider client={client}>
            <ConfirmProvider>{ui}</ConfirmProvider>
          </QueryClientProvider>
        </MemoryRouter>
      </App>
    </ConfigProvider>,
  );
}

describe("P5-24 G05 非重叠业务表单 422 字段绑定与聚焦", () => {
  it("安全策略表单把后端 outboundAllowlist 422 映射到 allowlistText 并保留草稿", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } } });
    const perms = ["system.integration:read", "system.integration:write", "system.user:read", "system.user:write"];
    qc.setQueryData(authKeys.me, { user: { id: "u1", isAdmin: true } });
    qc.setQueryData(authKeys.navigation(""), { permissions: perms, platformPermissions: perms });
    qc.setQueryData(adminKeys.integrationsStatus, { integrations: {} });
    qc.setQueryData(adminKeys.settingsAll, {
      security: { outboundStrict: true, outboundAllowlist: ["https://ok.example"], sensitiveWords: [], auditRetentionDays: 180 },
      salt: { errorKeywords: [] },
    });
    qc.setQueryData(adminKeys.authSettings, {
      enforceAdminMfa: false,
      passwordExpiryDays: 90,
      passwordNoticeDays: 14,
      maxConcurrentSessions: 5,
      idleTimeoutMinutes: 30,
      absoluteTimeoutHours: 24,
    });

    const saveSec = vi.spyOn(adminApi, "saveSecuritySettings").mockRejectedValue(
      new ApiError(422, "校验失败", "VALIDATION_FAILED", {
        fields: [{ field: "outboundAllowlist", message: "白名单条目包含非法主机" }],
      }),
    );

    renderWithProviders(<IntegrationsSecuritySection />, qc);

    const allowlist = document.getElementById("allowlistText") as HTMLTextAreaElement;
    expect(allowlist).not.toBeNull();
    fireEvent.change(allowlist, { target: { value: "http://bad-entry.invalid" } });
    const saveBtns = screen.getAllByRole("button", { name: "保存" });
    fireEvent.click(saveBtns[0]);

    await waitFor(() => expect(saveSec).toHaveBeenCalledTimes(1));
    await waitFor(() => {
      const explain = document.querySelector(".ant-form-item-explain-error");
      expect(explain?.textContent).toContain("白名单条目包含非法主机");
    });
    expect(allowlist.value).toBe("http://bad-entry.invalid");
  });

  it("Salt 关键字表单把 422 errorKeywords 标到文本域下方并保留草稿", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } } });
    const perms = ["system.integration:read", "system.integration:write"];
    qc.setQueryData(authKeys.me, { user: { id: "u1", isAdmin: true } });
    qc.setQueryData(authKeys.navigation(""), { permissions: perms, platformPermissions: perms });
    qc.setQueryData(adminKeys.settingsAll, { salt: { errorKeywords: ["FATAL"] } });

    const saveSalt = vi.spyOn(adminApi, "saveSaltSettings").mockRejectedValue(
      new ApiError(422, "关键字超限", "VALIDATION_FAILED", {
        fields: [{ field: "errorKeywords", message: "关键字列表格式无效" }],
      }),
    );

    renderWithProviders(<IntegrationsSaltSection />, qc);

    const input = document.getElementById("errorKeywords") as HTMLTextAreaElement;
    expect(input).not.toBeNull();
    fireEvent.change(input, { target: { value: "FATAL\nBAD_RULE" } });
    fireEvent.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(saveSalt).toHaveBeenCalledTimes(1));
    await waitFor(() => {
      const explain = document.querySelector(".ant-form-item-explain-error");
      expect(explain?.textContent).toContain("关键字列表格式无效");
    });
    expect(input.value).toBe("FATAL\nBAD_RULE");
  });

  it("目标环境抽屉在 422 时将 slug 错误标到输入框下、不关闭抽屉且保留输入", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } } });
    const perms = ["env.settings:read", "env.settings:write"];
    qc.setQueryData(authKeys.navigation("main"), { environmentId: "main", permissions: perms, platformPermissions: [], envPermissions: perms });
    qc.setQueryData(adminKeys.envSettings("main"), { environments: [], applications: [] });

    const cmd = vi.spyOn(adminApi, "settingsCommand").mockRejectedValue(
      new ApiError(422, "字段错误", "VALIDATION_FAILED", {
        fields: [{ field: "slug", message: "目标环境标识仅支持小写字母和连字符" }],
      }),
    );

    renderWithProviders(<EnvTargetsSection envId="main" />, qc);

    fireEvent.click(screen.getByRole("button", { name: /新建|添加/ }));
    const slugInput = (await waitFor(() => {
      const el = document.getElementById("slug") as HTMLInputElement | null;
      expect(el).not.toBeNull();
      return el!;
    }));
    const nameInput = document.getElementById("name") as HTMLInputElement;
    fireEvent.change(slugInput, { target: { value: "Bad_Slug!" } });
    fireEvent.change(nameInput, { target: { value: "测试目标" } });
    fireEvent.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(cmd).toHaveBeenCalledTimes(1));
    await waitFor(() => {
      const explain = document.querySelector(".ant-form-item-explain-error");
      expect(explain?.textContent).toContain("目标环境标识仅支持小写字母和连字符");
    });
    expect(slugInput.value).toBe("Bad_Slug!");
    expect(nameInput.value).toBe("测试目标");
  });
});
