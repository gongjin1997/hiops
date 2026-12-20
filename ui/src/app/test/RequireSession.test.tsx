import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ConsoleIndex, RequireSession } from "../guards";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

function mountAt(initialPath: string, meResponse: unknown) {
  const seenPaths: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: string | URL) => {
    const pathname = new URL(String(input), "http://local").pathname;
    seenPaths.push(pathname);
    if (pathname.endsWith("/me")) {
      return Response.json(meResponse);
    }
    if (pathname.endsWith("/environments")) {
      return Response.json({ error: { code: "password_change_required", message: "请先修改密码" } }, { status: 403 });
    }
    return Response.json({}, { status: 404 });
  }));

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createMemoryRouter([
    { path: "/login", element: <div data-testid="login-marker">登录改密入口</div> },
    {
      element: <RequireSession />,
      children: [
        { path: "/console", element: <ConsoleIndex /> },
        { path: "/account/tokens", element: <div data-testid="tokens-marker">个人令牌</div> },
      ],
    },
  ], { initialEntries: [initialPath] });

  render(
    <ConfigProvider theme={{ token: { motion: false } }}>
      <App>
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </App>
    </ConfigProvider>,
  );
  return { router, seenPaths };
}

describe("RequireSession 强制改密路由守卫（P6-03 / 7.9）", () => {
  it("mustChangePassword=true 时访问 /console 直接跳 /login 且不请求 /environments", async () => {
    const { router, seenPaths } = mountAt("/console", {
      user: { id: "u-temp", name: "新成员", username: "temp_member", isAdmin: false },
      platformPermissions: [],
      envPermissions: [],
      security: {
        mustChangePassword: true,
        passwordExpired: false,
        passwordExpiringSoon: false,
        passwordExpiresInDays: 0,
        mfaEnabled: false,
        mfaEnrollmentRequired: false,
      },
    });
    expect(await screen.findByTestId("login-marker")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/login");
    expect(seenPaths.some((p) => p.endsWith("/environments"))).toBe(false);
  });

  it("passwordExpired=true 时访问 /account/tokens 直接跳 /login", async () => {
    const { router } = mountAt("/account/tokens", {
      user: { id: "u-exp", name: "过期成员", username: "exp_member", isAdmin: false },
      platformPermissions: [],
      envPermissions: [],
      security: {
        mustChangePassword: false,
        passwordExpired: true,
        passwordExpiringSoon: false,
        passwordExpiresInDays: 0,
        mfaEnabled: false,
        mfaEnrollmentRequired: false,
      },
    });
    expect(await screen.findByTestId("login-marker")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/login");
  });

  it("密码状态正常时正常放行 /account/tokens", async () => {
    const { router } = mountAt("/account/tokens", {
      user: { id: "u-ok", name: "正常成员", username: "ok_member", isAdmin: false },
      platformPermissions: [],
      envPermissions: [],
      security: {
        mustChangePassword: false,
        passwordExpired: false,
        passwordExpiringSoon: false,
        passwordExpiresInDays: 90,
        mfaEnabled: false,
        mfaEnrollmentRequired: false,
      },
    });
    expect(await screen.findByTestId("tokens-marker")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/account/tokens");
  });
});
