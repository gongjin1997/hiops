// 删除执行账号（D61，docs/design/页面设计.md 运维作业 › 执行账号）：删除在“更多”里，确认框写明凭据清掉、记录保留、
// 名称可再用；失败原因留在确认框，成功后这一行消失；只读成员没有删除。
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App, ConfigProvider } from "antd";
import { createMemoryRouter, RouterProvider } from "react-router";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { msg } from "@/i18n";
import { ConfirmProvider } from "@/foundation";
import { AccountsPage } from "../pages/AccountsPage";

const A = msg.ops.accounts;
const env = "main";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const base = { envId: env, authKind: "password", description: "", hasSecret: true, updatedAt: "2026-12-01T00:00:00Z" };
const initial = [
  { ...base, id: "a1", name: "部署账号", username: "deploy" },
  { ...base, id: "a2", name: "值班账号", username: "oncall", authKind: "os_user", hasSecret: false },
];

function mount(permissions: string[], refuse = { value: false }) {
  let accounts = [...initial];
  const deletes: string[] = [];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(authKeys.me, { user: { id: "u1", subjectType: "user" } });
  client.setQueryData(authKeys.navigation(env), { environmentId: env, permissions });
  client.setQueryData(envKeys.list, [{ id: env, appId: "one" }]);
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const u = new URL(url, "http://local");
    if ((init?.method ?? "GET") === "DELETE") {
      deletes.push(u.pathname);
      if (refuse.value) return Response.json({ error: { message: "执行账号不存在" } }, { status: 404 });
      const id = decodeURIComponent(u.pathname.split("/").pop() ?? "");
      accounts = accounts.filter((a) => a.id !== id);
      return Response.json({ deleted: true });
    }
    if (u.pathname.endsWith(`/environments/${env}/ops/accounts`)) {
      return Response.json({ items: accounts, total: accounts.length, page: 1, pageSize: 20 });
    }
    return Response.json({ error: { message: "not found" } }, { status: 404 });
  });
  const router = createMemoryRouter([{ path: "/console/env/:env/ops/accounts", element: <AccountsPage /> }], {
    initialEntries: [`/console/env/${env}/ops/accounts`],
  });
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <App>
        <QueryClientProvider client={client}>
          <ConfirmProvider>
            <RouterProvider router={router} />
          </ConfirmProvider>
        </QueryClientProvider>
      </App>
    </ConfigProvider>,
  );
  return deletes;
}

const rowOf = async (name: string) => within((await screen.findByText(name)).closest("tr") as HTMLElement);

describe("删除执行账号（D61）", () => {
  it("确认框写明凭据清掉、记录保留；失败留在确认框，成功后行消失", async () => {
    const refuse = { value: true };
    const deletes = mount(["ops.record:read", "ops.account:write"], refuse);
    fireEvent.click((await rowOf("部署账号")).getByRole("button", { name: /更多/ }));
    fireEvent.click(await screen.findByRole("menuitem", { name: A.remove }));

    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(A.removeTitle("部署账号"))).toBeTruthy();
    expect(within(dialog).getByText(/保存的凭据会一并清掉。账号记录保留，名称可以再用/)).toBeTruthy();

    fireEvent.click(within(dialog).getByRole("button", { name: A.remove }));
    expect(await within(dialog).findByText("执行账号不存在")).toBeTruthy();
    expect(deletes).toEqual([`/api/v1/environments/${env}/ops/accounts/a1`]);

    refuse.value = false;
    fireEvent.click(within(dialog).getByRole("button", { name: A.remove }));
    await waitFor(() => expect(screen.queryByText("部署账号")).toBeNull());
    expect(screen.getByText("值班账号")).toBeTruthy();
    expect(deletes).toEqual([`/api/v1/environments/${env}/ops/accounts/a1`, `/api/v1/environments/${env}/ops/accounts/a1`]);
    expect(await screen.findByText(A.removed)).toBeTruthy();
  });

  it("只读成员没有删除", async () => {
    mount(["ops.record:read"]);
    const row = await rowOf("部署账号");
    expect(row.queryByRole("button", { name: /更多/ })).toBeNull();
    expect(row.queryByRole("button", { name: A.remove })).toBeNull();
  });
});
