import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

it("页面出错时给中文说明，菜单还能用", async () => {
  vi.spyOn(console, "error").mockImplementation(() => {});
  const me = { user: { username: "wang", name: "", role: "admin" }, envs: [{ id: "e1", name: "默认环境" }], settings: { site: "", timezone: "Asia/Shanghai" }, version: "1", addresses: [], importDir: "" };
  vi.stubGlobal("fetch", async (url: string) => new Response(JSON.stringify(url === "/api/me" ? me : url.startsWith("/api/hosts") ? [{ id: "坏数据" }] : []), { status: 200 }));
  window.history.pushState({}, "", "/hosts");
  const { App } = await import("../App");
  render(<App />);
  expect(await screen.findByText("页面出错了")).toBeTruthy();
  expect(screen.getByRole("button", { name: "刷新页面" })).toBeTruthy();
  fireEvent.click(screen.getByRole("link", { name: "操作记录" }));
  expect(await screen.findByRole("heading", { name: "操作记录" })).toBeTruthy();
  expect(screen.queryByText("页面出错了")).toBeNull();
});
