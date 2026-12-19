// 侧栏目录树键盘导航与项级“更多”菜单回焦回归（DESIGN.md 5.9、8.8）：
// 1. 方向键移动与展开收起正常，选中仅在回车/点击时触发；
// 2. 项级“更多”菜单按 Enter/ArrowDown 进入后，Esc 均回到同一行触发按钮，不掉回 BODY，不触发树节点选择；
// 3. 禁用项跳过且展示原因，外部移焦或动作回调接管焦点时不抢焦。
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ConfigProvider } from "antd";
import { msg } from "@/i18n";
import { SideTree, type TreeItem } from "../SideTree";

const root: TreeItem = {
  key: "all",
  label: "全部主机",
  count: 18,
  children: [
    {
      key: "trade",
      label: "核心交易",
      count: 12,
      children: [{ key: "order", label: "订单模块", count: 6, children: [] }],
    },
    { key: "data", label: "数据平台", count: 6, children: [] },
  ],
};

const codes = { Enter: 13, " ": 32, ArrowDown: 40, ArrowUp: 38, ArrowLeft: 37, ArrowRight: 39, Escape: 27 };
function press(key: keyof typeof codes) {
  const event = { key, which: codes[key], keyCode: codes[key] };
  fireEvent.keyDown(document.activeElement!, event);
  fireEvent.keyUp(document.activeElement!, event);
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("SideTree 键盘导航与项级更多菜单 Esc 回焦", () => {
  it("方向键遍历树节点、展开收起，进入项级更多菜单后 Esc 回到同一触发按钮", async () => {
    const onSelect = vi.fn();
    const rename = vi.fn();
    const blocked = vi.fn();
    const remove = vi.fn();

    render(
      <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
        <SideTree
          label="业务拓扑"
          placeholder="搜索分组"
          root={root}
          selected="trade"
          onSelect={onSelect}
          noMatch="无匹配"
          menu={(key) =>
            key === "all"
              ? []
              : [
                  { key: "rename", label: "重命名", onClick: rename },
                  { key: "move", label: "移动", onClick: blocked, disabled: true, disabledReason: "根节点锁定" },
                  { key: "remove", label: "删除", danger: true, onClick: remove },
                ]
          }
        />
        <button type="button">外部焦点</button>
      </ConfigProvider>,
    );

    // 树节点键盘移动与收起展开
    const tradeRow = screen.getByRole("treeitem", { name: "核心交易" });
    tradeRow.focus();
    expect(tradeRow.getAttribute("aria-expanded")).toBe("true");
    press("ArrowLeft");
    expect(tradeRow.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByRole("treeitem", { name: "订单模块" })).toBeNull();
    press("ArrowRight");
    expect(tradeRow.getAttribute("aria-expanded")).toBe("true");
    expect(screen.getByRole("treeitem", { name: "订单模块" })).toBeTruthy();

    // 项级“更多”菜单：Enter 打开 -> ArrowDown 跳过禁用项 -> Esc 回到同一触发按钮
    const moreBtn = screen.getByRole("button", { name: msg.common.moreOf("核心交易") });
    moreBtn.focus();
    press("Enter");
    const menu = await screen.findByRole("menu", { name: msg.common.moreOf("核心交易") });
    await waitFor(() => expect(menu.contains(document.activeElement)).toBe(true));
    expect(within(menu).getByText("根节点锁定")).toBeTruthy();

    press("ArrowDown");
    expect(document.activeElement?.textContent).toBe("重命名");
    press("ArrowDown");
    expect(document.activeElement?.textContent).toBe("删除");

    press("Escape");
    expect(document.activeElement).toBe(moreBtn);
    expect(moreBtn.getAttribute("aria-expanded")).toBe("false");
    expect(onSelect).not.toHaveBeenCalled();
    expect(rename).not.toHaveBeenCalled();
    expect(blocked).not.toHaveBeenCalled();
    expect(remove).not.toHaveBeenCalled();
  });

  it("菜单动作主动转移焦点时不抢回触发按钮", async () => {
    const jump = vi.fn(() => screen.getByRole("button", { name: "外部目标" }).focus());
    render(
      <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
        <SideTree
          label="业务拓扑"
          placeholder="搜索分组"
          root={root}
          selected="trade"
          onSelect={vi.fn()}
          noMatch="无匹配"
          menu={(key) => (key === "trade" ? [{ key: "jump", label: "转到编辑", onClick: jump }] : [])}
        />
        <button type="button">外部目标</button>
      </ConfigProvider>,
    );

    const moreBtn = screen.getByRole("button", { name: msg.common.moreOf("核心交易") });
    moreBtn.focus();
    press("ArrowDown");
    expect(document.activeElement?.textContent).toBe("转到编辑");
    press("Enter");
    expect(jump).toHaveBeenCalledOnce();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "外部目标" }));
  });
});
