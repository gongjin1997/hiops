import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HexGrid, hexFootSummary, hexSizeFor, type HexGroup, type HexMode } from "../HexGrid";
import { summarize } from "../aggregate";

afterEach(cleanup);

const labels = { ok: "正常", warn: "告警", err: "失联", idle: "未接入" };
const normal = { mode: "node" as const, labels, ariaLabel: "主机列表" };

function make(key: string, count: number, states: string[] = ["ok"], name = key): HexGroup {
  return {
    key, name,
    items: Array.from({ length: count }, (_, i) => ({
      id: key + "-" + i,
      name: key + " 主机 " + i,
      state: states[i] ?? states[0],
    })),
  };
}

const grid = () => screen.getByRole("grid");
const cells = () => screen.getAllByRole("gridcell");
const active = () => document.getElementById(grid().getAttribute("aria-activedescendant")!);
const path = (element: Element) => element.querySelector("path")!;
const fill = (element: Element) => path(element).getAttribute("fill");
const large = () => [make("甲", 4998), make("乙", 3, ["ok", "warn", "err"])];

it("保留原格宽和 500 / 501 可访问性边界", () => {
  expect([200, 201, 1000, 1001, 5000].map(hexSizeFor)).toEqual([28, 16, 16, 10, 10]);
  const { rerender } = render(<HexGrid {...normal} groups={[make("组", 500)]} />);
  expect(cells()).toHaveLength(500);
  rerender(<HexGrid {...normal} groups={[make("组", 501)]} />);
  expect(screen.queryByRole("grid")).toBeNull();
  expect(screen.getByRole("img").getAttribute("aria-label")).toContain("501 台，异常 0。逐台浏览请切换到表格视图");
});

it("5000 台仍绘制 5000 格。跨组累计 5001 台只绘制非空分组，再回到 5000 台还原", () => {
  const groups = [make("甲", 4999), make("乙", 1)];
  const { container, rerender } = render(<HexGrid {...normal} size={10} groups={groups} />);
  expect(container.querySelectorAll("svg g")).toHaveLength(5000);
  rerender(<HexGrid {...normal} size={10} groups={[...groups, make("丙", 1), make("空", 0)]} />);
  expect(cells()).toHaveLength(3);
  expect(container.querySelectorAll("svg g")).toHaveLength(3);
  expect(screen.getByText("5001 台")).toBeTruthy();
  fireEvent.click(cells()[2]);
  expect(cells()).toHaveLength(1);
  rerender(<HexGrid {...normal} size={10} groups={groups} />);
  expect(screen.queryByText("返回分组")).toBeNull();
  expect(container.querySelectorAll("svg g")).toHaveLength(5000);
});

it.each<[HexMode, string[]]>([
  ["node", ["err", "warn", "idle", "ok"]],
  ["check", ["err", "warn", "idle", "ok"]],
  ["run", ["err", "run", "wait", "skip", "ok"]],
  ["version", ["idle", "v3", "v2", "v1"]],
])("%s 每个级别在后出现也能代表整组，计数不改变输入", (mode, order) => {
  for (let i = 0; i < order.length; i++) {
    const states = order.slice(i).reverse();
    const group = make("x", states.length, states);
    const summary = summarize(mode, [group]).summaries.get("x")!;
    expect(summary.state).toBe(order[i]);
    expect([...summary.counts.values()].reduce((a, n) => a + n, 0)).toBe(states.length);
    expect(group.items.map(o => o.state)).toEqual(states);
  }
});

it("组名相同仍按键区分，悬停列出真实合计、各状态和未知项，图例不改变最差值", () => {
  const groups = [make("a", 4996, ["ok"], "同名"), make("b", 5, ["ok", "warn", "err", "err", "other"], "同名")];
  const { container } = render(<>
    <HexGrid {...normal} groups={groups} unit="个" hidden={["err"]} onlyBad badFirst />
    <footer>{hexFootSummary("node", groups, labels, "个")}</footer>
  </>);
  const cell = cells()[0];
  expect(fill(cell)).toBe("var(--hi-hex-err)");
  expect(fill(cells()[1])).toBe("var(--hi-hex-ok)");
  expect(cell.getAttribute("aria-label")).toContain("未知 1 个");
  fireEvent.mouseEnter(cell);
  const tip = screen.getByRole("tooltip");
  expect(tip.textContent).toContain("5 个");
  expect(Array.from(tip.querySelectorAll("dd"), e => e.textContent)).toEqual(["1 个", "1 个", "2 个", "0 个", "1 个"]);
  expect(container.querySelector("footer")!.textContent).toContain("5001 个");
  expect(screen.getByText("失联 2")).toBeTruthy();
  fireEvent.mouseLeave(cell);
  expect(screen.queryByRole("tooltip")).toBeNull();
});

it("键盘聚焦和鼠标指向同一份摘要，回车进入时落到已选成员，返回定位原组", async () => {
  const user = userEvent.setup();
  const groups = large(), onSelect = vi.fn(), onOpen = vi.fn();
  const selected = new Set(["甲-22", "乙-1"]);
  render(<HexGrid {...normal} groups={groups} selected={selected} onSelect={onSelect} onOpen={onOpen} />);
  await user.tab();
  expect(document.activeElement).toBe(grid());
  expect(active()).toBe(cells()[0]);
  expect(active()?.querySelector('path[stroke="var(--hi-color-accent)"]')).toBeTruthy();
  await user.keyboard("{ArrowRight}");
  expect(active()).toBe(cells()[1]);
  expect(screen.getByRole("tooltip").textContent).toContain("乙");
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("tooltip")).toBeNull();
  await user.keyboard("{Enter}");
  expect(onSelect).not.toHaveBeenCalled();
  expect(onOpen).not.toHaveBeenCalled();
  expect(cells()).toHaveLength(3);
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "返回分组" }));
  await user.tab();
  expect(active()).toBe(cells()[1]);
  expect(active()?.getAttribute("aria-selected")).toBe("true");
  await user.keyboard("{ArrowRight} {Enter}");
  expect(onSelect).toHaveBeenCalledWith(new Set(["甲-22", "乙-1", "乙-2"]));
  expect(onOpen.mock.calls[0][0]).toBe(groups[1].items[2]);
  expect(selected.size).toBe(2);
  await user.keyboard("{Escape}");
  expect(document.activeElement).toBe(grid());
  expect(active()).toBe(cells()[1]);
  await user.keyboard(" ");
  expect(cells()).toHaveLength(3);
  expect(onSelect).toHaveBeenCalledTimes(1);
});

it("原选择回调只接收真实 ID，原打开回调只接收真实项，不能用分组标识批选", () => {
  const groups = large(), onSelect = vi.fn(), onOpen = vi.fn();
  render(<HexGrid {...normal} groups={groups} selected={new Set(["甲-1"])} onOpen={onOpen} onSelect={onSelect} />);
  fireEvent.click(cells()[1], { shiftKey: true });
  expect(onSelect).not.toHaveBeenCalled();
  expect(onOpen).not.toHaveBeenCalled();
  fireEvent.click(cells()[0], { shiftKey: true });
  expect(onSelect).toHaveBeenCalledWith(new Set(["甲-1", "乙-0"]));
  fireEvent.click(cells()[1]);
  expect(onOpen.mock.calls[0][0]).toBe(groups[1].items[1]);
  fireEvent.click(screen.getByRole("button", { name: "返回分组" }));
  expect(active()).toBe(cells()[1]);
});

it("单组自身超过 5000 也能进入成员层，不会递归聚合或丢失回调", () => {
  const one = make("single", 5001, ["ok", "err"]);
  const onOpen = vi.fn();
  const { container } = render(<HexGrid {...normal} groups={[one]} onOpen={onOpen} />);
  expect(cells()).toHaveLength(1);
  fireEvent.click(cells()[0]);
  expect(screen.getByRole("img").getAttribute("aria-label")).toContain("5001 台，异常 1");
  const members = container.querySelectorAll("svg g");
  expect(members).toHaveLength(5001);
  fireEvent.click(members[5000]);
  expect(onOpen.mock.calls[0][0]).toBe(one.items[5000]);
});

it("刷新、重新排序和分组移除按键定位，空组不残留", async () => {
  const groups = large();
  const { rerender } = render(<HexGrid {...normal} groups={groups} />);
  const user = userEvent.setup();
  await user.tab();
  await user.keyboard("{ArrowRight}");
  const altered = make("乙", 3, ["warn"]);
  rerender(<HexGrid {...normal} groups={[altered, groups[0]]} />);
  expect(active()).toBe(cells()[0]);
  expect(fill(active()!)).toBe("var(--hi-hex-warn)");
  await user.keyboard("{Enter}");
  expect(cells()).toHaveLength(3);
  rerender(<HexGrid {...normal} groups={[make("丙", 5001)]} />);
  expect(screen.queryByText("返回分组")).toBeNull();
  expect(cells()).toHaveLength(1);
  expect(active()).toBe(cells()[0]);
  rerender(<HexGrid {...normal} groups={groups} />);
  expect(cells()).toHaveLength(2);
});

it("超过 500 组仍提供按组进入的键盘路径，返回恢复选择器", async () => {
  const user = userEvent.setup();
  const groups = Array.from({ length: 501 }, (_, i) => make(String(i), 10));
  render(<HexGrid {...normal} groups={groups} />);
  expect(screen.queryByRole("grid")).toBeNull();
  expect(screen.getByRole("img").getAttribute("aria-label")).toContain("5010 台");
  const select = screen.getByRole("combobox", { name: "选择分组" });
  await user.selectOptions(select, "500");
  await user.tab();
  await user.keyboard("{Enter}");
  expect(cells()).toHaveLength(10);
  expect(cells()[0].getAttribute("aria-label")).toContain("500 主机 0");
  await user.keyboard("{Escape}");
  expect(document.activeElement).toBe(screen.getByRole("combobox"));
  expect((document.activeElement as HTMLSelectElement).value).toBe("500");
});

it("普通图仍能跨组移动，空白列表没有伪造的格子", async () => {
  const user = userEvent.setup();
  const { rerender } = render(<HexGrid {...normal} groups={[make("甲", 2), make("乙", 2)]} />);
  await user.tab();
  await user.keyboard("{PageDown}");
  expect(active()).toBe(cells()[2]);
  await user.keyboard("{PageUp}");
  expect(active()).toBe(cells()[0]);
  rerender(<HexGrid {...normal} groups={[]} />);
  expect(screen.queryAllByRole("gridcell")).toHaveLength(0);
  expect(grid().hasAttribute("aria-activedescendant")).toBe(false);
});

it("首次定位已选分组。变更模式不残留旧分组，复用公开的 size 不影响 5001 的判定", () => {
  const groups = large();
  const { rerender } = render(<HexGrid {...normal} size={10} selected={new Set(["乙-2"])} groups={groups} />);
  expect(active()).toBe(cells()[1]);
  fireEvent.click(active()!);
  expect(active()).toBe(cells()[2]);
  rerender(<HexGrid mode="check" ariaLabel="检查" labels={labels} groups={groups} />);
  expect(screen.queryByText("返回分组")).toBeNull();
  expect(active()).toBe(cells()[0]);
});

it("同页多图的分组键相同也不共用活动格，异常计数使用成员数", () => {
  const groups = [make("a", 4999, ["err"]), make("b", 2, ["warn"])];
  render(<><HexGrid {...normal} groups={groups} /><HexGrid {...normal} groups={groups} /></>);
  const ids = screen.getAllByRole("grid").map(g => g.getAttribute("aria-activedescendant"));
  expect(new Set(ids).size).toBe(2);
  expect(screen.getAllByText("失联 4999")).toHaveLength(2);
  expect(screen.getAllByText("告警 2")).toHaveLength(2);
});
