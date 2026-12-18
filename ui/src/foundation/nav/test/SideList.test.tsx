import fs from "node:fs";
import path from "node:path";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ConfigProvider } from "antd";
import { tokens } from "@/design/tokens";
import { msg } from "@/i18n";
import s from "../sideList.module.css";
import { SideList, type SideItem } from "../SideList";

const rename = vi.fn(),
  move = vi.fn(),
  remove = vi.fn(),
  copy = vi.fn(),
  select = vi.fn(),
  create = vi.fn();
const first = { key: "rename", label: "重命名", onClick: rename };
const blocked = {
  key: "move",
  label: "移动到",
  onClick: move,
  disabled: true,
  disabledReason: "当前分区已锁定",
} as const;
const last = { key: "remove", label: "删除", onClick: remove, danger: true };
const normal = { key: "copy", label: "复制", onClick: copy };

function mount(menu: SideItem["menu"] = [first, blocked, last]) {
  return render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <SideList
        label="分区"
        groups={[
          {
            label: "配置标签",
            items: [
              { key: "a", label: "甲", count: 40, menu },
              { key: "b", label: "乙", count: 41, menu },
              { key: "c", label: "丙", menu: [false, null, undefined] },
            ],
          },
        ]}
        selected="a"
        onSelect={select}
        create={{ label: "新建分区", onClick: create }}
      />
      <button type="button">下一处</button>
    </ConfigProvider>,
  );
}

const trigger = (label = "乙") => screen.getByRole("button", { name: msg.common.moreOf(label) });
const codes = { Enter: 13, " ": 32, ArrowDown: 40, ArrowUp: 38, Escape: 27 };
function press(key: keyof typeof codes, repeat = false) {
  const event = { key, which: codes[key], keyCode: codes[key], repeat };
  fireEvent.keyDown(document.activeElement!, event);
  fireEvent.keyUp(document.activeElement!, event);
}
async function open(key: keyof typeof codes = "Enter", label = "乙") {
  const target = trigger(label);
  target.focus();
  press(key);
  const menu = await screen.findByRole("menu", { name: msg.common.moreOf(label) });
  await waitFor(() => expect(menu.contains(document.activeElement)).toBe(true));
  expect(target.getAttribute("aria-controls")).toBe(menu.id);
  expect(target.getAttribute("aria-expanded")).toBe("true");
  return menu;
}
function focused(text: string) {
  expect(document.activeElement?.getAttribute("role")).toBe("menuitem");
  expect(document.activeElement?.textContent).toBe(text);
}
function returned(label = "乙") {
  const target = trigger(label);
  expect(document.activeElement === target).toBe(true);
  expect(target.getAttribute("aria-expanded")).toBe("false");
  expect(target.getAttribute("aria-controls")).toBeNull();
  expect(select).not.toHaveBeenCalled();
}
beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  expect(move).not.toHaveBeenCalled();
  vi.restoreAllMocks();
  vi.clearAllMocks();
});

it.each(["Enter", " "] as const)("按 %s 打开后 ↓ 回车仅执行首个动作一次，主按钮不被触发", async (key) => {
  mount();
  const menu = await open(key);
  expect(document.activeElement === menu).toBe(true);
  expect(rename).not.toHaveBeenCalled();
  press("ArrowDown");
  focused("重命名");
  press("Enter");
  expect(rename).toHaveBeenCalledOnce();
  expect(remove).not.toHaveBeenCalled();
  returned();
});
it("上下移动跳过禁用项和分隔线，首尾循环，危险操作只在回车后触发", async () => {
  mount();
  const menu = await open();
  const entries = within(menu).getAllByRole("menuitem");
  expect(entries).toHaveLength(3);
  expect(entries[1].getAttribute("aria-disabled")).toBe("true");
  expect(within(entries[1]).getByText(blocked.disabledReason)).toBeTruthy();
  expect(within(menu).getByRole("separator").nextElementSibling).toBe(entries[2]);
  press("ArrowDown");
  focused("重命名");
  press("ArrowDown");
  focused("删除");
  press("ArrowDown");
  focused("重命名");
  press("ArrowUp");
  focused("删除");
  press("ArrowUp");
  focused("重命名");
  expect(remove).not.toHaveBeenCalled();
  press("ArrowDown");
  press("Enter");
  expect(remove).toHaveBeenCalledOnce();
  expect(rename).not.toHaveBeenCalled();
  returned();
});
it.each(["甲", "乙"])("从 %s 打开后 Esc 直接关闭并回到同一按钮", async (label) => {
  mount();
  await open("Enter", label);
  press("Escape");
  returned(label);
  expect(rename).not.toHaveBeenCalled();
  expect(remove).not.toHaveBeenCalled();
});
it("显式聚焦菜单首项后下移可跳过禁用项，Esc 返回未选中行", async () => {
  mount();
  const target = trigger();
  fireEvent.click(target);
  const menu = await screen.findByRole("menu");
  within(menu).getByRole("menuitem", { name: "重命名" }).focus();
  press("ArrowDown");
  focused("删除");
  press("Escape");
  returned();
  expect(remove).not.toHaveBeenCalled();
});
it.each([
  ["ArrowDown", "重命名"],
  ["ArrowUp", "复制"],
] as const)("触发器 %s 直接定位到 %s，无危险项不加分隔线", async (key, name) => {
  mount([false, blocked, null, first, undefined, normal]);
  const menu = await open(key);
  focused(name);
  expect(within(menu).queryByRole("separator")).toBeNull();
  press("Escape");
  returned();
});
it("唯一危险项不会因打开或持续按键而自动执行", async () => {
  mount([last]);
  await open("ArrowDown");
  focused("删除");
  press("ArrowDown");
  press("ArrowUp");
  press("Enter", true);
  expect(remove).not.toHaveBeenCalled();
  press("Enter");
  expect(remove).toHaveBeenCalledOnce();
  returned();
});
it("全禁用也可阅读原因，键盘和鼠标均不执行，Esc 可退出", async () => {
  mount([blocked]);
  const menu = await open();
  press("ArrowDown");
  press("ArrowUp");
  press("Enter");
  expect(document.activeElement === menu).toBe(true);
  expect(within(menu).getByText(blocked.disabledReason)).toBeTruthy();
  fireEvent.click(within(menu).getByText(blocked.label));
  press("Escape");
  returned();
});
it("鼠标正常执行，空操作不提供菜单，列表主按钮和新建按钮仍独立", async () => {
  mount([first, blocked, normal]);
  expect(screen.queryByRole("button", { name: msg.common.moreOf("丙") })).toBeNull();
  fireEvent.click(trigger());
  const menu = await screen.findByRole("menu");
  fireEvent.click(within(menu).getByText("复制"));
  expect(copy).toHaveBeenCalledOnce();
  expect(select).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: /^丙/ }));
  expect(select).toHaveBeenCalledExactlyOnceWith("c");
  fireEvent.click(screen.getByText("新建分区"));
  expect(create).toHaveBeenCalledOnce();
});
it("回调已经转移焦点时不抢回", async () => {
  const action = vi.fn(() => screen.getByText("下一处").focus());
  mount([{ ...first, onClick: action }]);
  await open("ArrowDown");
  press("Enter");
  expect(action).toHaveBeenCalledOnce();
  expect(document.activeElement === screen.getByText("下一处")).toBe(true);
});

// 不让任何动画帧夹在按键之间。只在序列结束后推进首帧，检查没有迟到的动作或移焦。
it.each([
  ["ArrowDown", "重命名", null, "重命名"],
  ["ArrowUp", "复制", null, "复制"],
  ["ArrowDown", "重命名", "ArrowDown", "复制"],
  ["ArrowUp", "复制", "ArrowUp", "重命名"],
  ["ArrowDown", "重命名", "ArrowUp", "复制"],
  ["ArrowUp", "复制", "ArrowDown", "重命名"],
] as const)("首帧前 %s 定位%s，再按 %s 后回车只执行%s", (key, initial, next, target) => {
  vi.useFakeTimers({ toFake: ["requestAnimationFrame", "cancelAnimationFrame"] });
  mount([first, blocked, normal]);
  trigger().focus();
  press(key);
  focused(initial);
  if (next) press(next);
  focused(target);
  expect(rename).not.toHaveBeenCalled();
  expect(copy).not.toHaveBeenCalled();
  press("Enter");
  const check = () => {
    expect(rename).toHaveBeenCalledTimes(target === "重命名" ? 1 : 0);
    expect(copy).toHaveBeenCalledTimes(target === "复制" ? 1 : 0);
    returned();
  };
  check();
  act(() => vi.advanceTimersToNextFrame());
  check();
});

it.each(["Escape", "关闭", "外部焦点", "切行"] as const)("首帧前%s后没有残留的动作或移焦", (kind) => {
  vi.useFakeTimers({ toFake: ["requestAnimationFrame", "cancelAnimationFrame"] });
  const view = mount([first, blocked, normal]);
  const button = trigger();
  button.focus();
  press("ArrowUp");
  focused("复制");
  if (kind === "Escape") {
    press("Escape");
    returned();
  } else if (kind === "关闭") {
    view.unmount();
  } else if (kind === "外部焦点") {
    screen.getByText("下一处").focus();
  } else {
    trigger("甲").focus();
    press("ArrowDown");
    focused("重命名");
    press("Escape");
    returned("甲");
  }
  const current = document.activeElement;
  act(() => vi.advanceTimersToNextFrame());
  expect(document.activeElement === current).toBe(true);
  expect(rename).not.toHaveBeenCalled();
  expect(copy).not.toHaveBeenCalled();
  expect(select).not.toHaveBeenCalled();
});

it("项级更多按钮使用 24px 小控件尺寸令牌（WCAG 2.2 / DESIGN.md 5.9），选中项与普通项均挂载独立触发器", () => {
  mount();
  const css = fs.readFileSync(path.resolve(__dirname, "../sideList.module.css"), "utf8");
  const moreRule = /\.more\s*\{[^}]*\}/.exec(css)?.[0] ?? "";
  expect(moreRule).toContain("width: var(--hi-size-control-sm)");
  expect(moreRule).toContain("height: var(--hi-size-control-sm)");
  expect(Number.parseInt(tokens["size-control-sm"], 10)).toBeGreaterThanOrEqual(24);

  const selectedMore = trigger("甲");
  const idleMore = trigger("乙");
  expect(selectedMore.className).toContain(s.more);
  expect(idleMore.className).toContain(s.more);
  expect(selectedMore.closest("li")?.className).toContain(s.hasMenu);
  expect(selectedMore.closest("li")?.className).toContain(s.on);
  expect(idleMore.closest("li")?.className).toContain(s.hasMenu);
  expect(idleMore.closest("li")?.className).not.toContain(s.on);
  expect(screen.queryByRole("button", { name: msg.common.moreOf("丙") })).toBeNull();
});
