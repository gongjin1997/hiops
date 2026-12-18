import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ConfigProvider } from "antd";
import { msg } from "@/i18n";
import { Toolbar, type BatchAction } from "../Toolbar";

// 测试环境量不到宽度：按调用顺序给出工具栏和右侧两组的宽度（Toolbar 每次渲染先量整行、再量右侧）
const size = vi.hoisted(() => ({ bar: 0, right: 0, calls: 0 }));
vi.mock("@/lib/compat/useElementWidth", () => ({
  useElementWidth: () => (size.calls++ % 2 === 0 ? size.bar : size.right),
}));

const run = vi.fn();
const exportRows = vi.fn();
const restart = vi.fn();
const remove = vi.fn();
const ACTIONS: BatchAction[] = [
  { key: "remove", label: "移出分组", danger: true, onClick: remove },
  { key: "run", label: "执行命令", onClick: run },
  { key: "export", label: "导出", onClick: exportRows },
  { key: "restart", label: "重启服务", onClick: restart },
];

function mount(bar: number, right: number) {
  size.bar = bar;
  size.right = right;
  size.calls = 0;
  return render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <Toolbar onRefresh={() => undefined} batch={{ count: 3, unit: "台", actions: ACTIONS, onClear: () => undefined }} />
    </ConfigProvider>,
  );
}

const region = () => screen.getByRole("region", { name: msg.common.selectedAnnounce("3", "台") });
const names = (el: HTMLElement) => within(el).getAllByRole("button").map((b) => b.textContent);

beforeEach(() => vi.clearAllMocks());
afterEach(cleanup);

it("宽度够时批量操作全部平铺，危险的在最后；刷新留在右侧", () => {
  mount(1200, 120);
  expect(names(region())).toEqual([msg.common.clearSelection, "执行命令", "导出", "重启服务", "移出分组"]);
  expect(screen.getByRole("button", { name: msg.common.refresh })).toBeTruthy();
});

it("放不下时工具栏仍是一行：后面的操作收进“更多”，危险的在菜单最后", async () => {
  // 可用 700 - 120 - 64 = 516，去掉数量和“取消选择”后 340：放得下“执行命令”“导出”和“更多”
  mount(700, 120);
  expect(names(region())).toEqual([msg.common.clearSelection, "执行命令", "导出", msg.common.more]);
  fireEvent.click(within(region()).getByRole("button", { name: msg.common.more }));
  const items = await screen.findAllByRole("menuitem");
  expect(items.map((i) => i.textContent)).toEqual(["重启服务", "移出分组"]);
  fireEvent.click(items[1]);
  expect(remove).toHaveBeenCalledTimes(1);
});

it("一个都放不下时全部收进“批量操作”", async () => {
  mount(400, 120);
  expect(names(region())).toEqual([msg.common.clearSelection, msg.common.batchActions]);
  fireEvent.click(within(region()).getByRole("button", { name: msg.common.batchActions }));
  const items = await screen.findAllByRole("menuitem");
  expect(items.map((i) => i.textContent)).toEqual(["执行命令", "导出", "重启服务", "移出分组"]);
  fireEvent.click(items[0]);
  expect(run).toHaveBeenCalledTimes(1);
});

it("不是下拉的少用条件写成 moreFields：在“更多筛选”里带标签竖排，生效的条件计入按钮上的数字", async () => {
  size.bar = 1200;
  size.right = 120;
  size.calls = 0;
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <Toolbar
        onRefresh={() => undefined}
        moreFields={[
          { key: "app", label: "按应用", active: true, node: <input aria-label="按应用" defaultValue="orders" /> },
          { key: "target", label: "按部署目标", active: false, node: <input aria-label="按部署目标" /> },
        ]}
      />
    </ConfigProvider>,
  );
  const more = screen.getByRole("button", { name: new RegExp(msg.common.moreFilters) });
  expect(more.textContent).toBe(msg.common.moreFilters + "1");
  fireEvent.click(more);
  expect(await screen.findByText("按部署目标")).toBeTruthy();
  expect((screen.getByLabelText("按应用") as HTMLInputElement).value).toBe("orders");
});

it("分隔线只隔开左边的刷新和工具：只有动作时不画，免得动作前面孤零零一条竖线", () => {
  size.bar = 1200;
  size.right = 300;
  const { container, unmount } = render(
    <ConfigProvider button={{ autoInsertSpace: false }}>
      <Toolbar actions={<button type="button">新建</button>} />
    </ConfigProvider>,
  );
  expect(screen.getByRole("button", { name: "新建" })).toBeTruthy();
  expect(container.querySelector(".ant-divider")).toBeNull();
  unmount();
  const again = render(
    <ConfigProvider button={{ autoInsertSpace: false }}>
      <Toolbar onRefresh={() => undefined} actions={<button type="button">新建</button>} />
    </ConfigProvider>,
  );
  expect(again.container.querySelector(".ant-divider")).not.toBeNull();
});
