import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "@/lib/router";
import { afterEach, expect, it, vi } from "vitest";
import { msg } from "@/i18n";
import { TabBar } from "../shell/TabBar";

const T = msg.shell.header.tabs;
afterEach(cleanup);

function mount(path: string) {
  const onMenu = vi.fn();
  const onSearch = vi.fn();
  render(
    <MemoryRouter initialEntries={[path]}>
      <TabBar homeHref="/console/env/main" onMenu={onMenu} onSearch={onSearch} menuOpen={false} />
    </MemoryRouter>,
  );
  return { onMenu, onSearch, nav: screen.getByRole("navigation", { name: T.label }) };
}

it("底部导航四个入口：在总览时总览高亮，菜单和搜索按钮交给外壳打开抽屉和搜索", () => {
  const { onMenu, onSearch } = mount("/console/env/main");
  expect(screen.getByRole("link", { name: T.home }).getAttribute("aria-current")).toBe("page");
  expect(screen.getByRole("link", { name: T.account }).getAttribute("href")).toBe("/account/profile");
  fireEvent.click(screen.getByRole("button", { name: T.menu }));
  fireEvent.click(screen.getByRole("button", { name: T.search }));
  expect(onMenu).toHaveBeenCalledTimes(1);
  expect(onSearch).toHaveBeenCalledTimes(1);
});

it("在业务页时“菜单”标为当前，在个人中心时“我的”标为当前", () => {
  mount("/console/env/main/assets/hosts");
  expect(screen.getByRole("link", { name: T.home }).getAttribute("aria-current")).toBeNull();
  expect(screen.getByRole("button", { name: T.menu }).hasAttribute("data-active")).toBe(true);
  cleanup();
  mount("/account/profile");
  expect(screen.getByRole("link", { name: T.account }).getAttribute("aria-current")).toBe("page");
  expect(screen.getByRole("button", { name: T.menu }).hasAttribute("data-active")).toBe(false);
});
