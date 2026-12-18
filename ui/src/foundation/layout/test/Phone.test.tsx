// 手机布局（DESIGN.md 3.6）：底座按视口宽度改排，业务页面不用各自判断。
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Button, ConfigProvider } from "antd";
import { msg } from "@/i18n";
import { MemoryRouter } from "react-router";
import { DataTable, DescriptionList, LOADED, SectionNav, SideList, SplitPanel, type Column } from "@/foundation";
import { Toolbar } from "../../toolbar/Toolbar";
import { PHONE_QUERY, usePhone, useViewportMarks } from "@/lib/compat/useMedia";

let phone = true;
function stubMedia() {
  vi.stubGlobal("matchMedia", (query: string) => ({
    // 手机断点和“整页滚动”都按 max-width 767 判断
    matches: phone && query.includes("max-width: 767px"),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  }));
}

beforeEach(() => { phone = true; stubMedia(); });
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function Probe() {
  return <span>{usePhone() ? "phone" : "desk"}</span>;
}

it("usePhone 跟着视口断点走", () => {
  expect(PHONE_QUERY).toBe("(max-width: 767px)");
  render(<Probe />);
  expect(screen.getByText("phone")).toBeTruthy();
  cleanup();
  phone = false;
  render(<Probe />);
  expect(screen.getByText("desk")).toBeTruthy();
});

function Marks() {
  useViewportMarks();
  return null;
}

it("视口档位挂到 <html> 上供业务样式用：手机两个标记都有，桌面都没有，卸载后清掉", () => {
  const root = document.documentElement;
  const view = render(<Marks />);
  expect(root.hasAttribute("data-hi-flow")).toBe(true);
  expect(root.hasAttribute("data-hi-phone")).toBe(true);
  view.unmount();
  expect(root.hasAttribute("data-hi-flow")).toBe(false);
  expect(root.hasAttribute("data-hi-phone")).toBe(false);
  phone = false;
  render(<Marks />);
  expect(root.hasAttribute("data-hi-flow")).toBe(false);
  expect(root.hasAttribute("data-hi-phone")).toBe(false);
});

it("分栏卡片在手机上改成上下排：没有拖动线，侧栏在前；侧栏在右时排到后面", () => {
  const view = render(<SplitPanel side={<div>侧栏</div>}><div>主栏</div></SplitPanel>);
  const panes = [...view.container.querySelectorAll("[data-split-pane]")].map((el) => el.getAttribute("data-split-pane"));
  expect(panes).toEqual(["side", "main"]);
  expect(view.container.querySelector(".ant-splitter-bar")).toBeNull();
  cleanup();
  const end = render(<SplitPanel side={<div>侧栏</div>} sidePosition="end"><div>主栏</div></SplitPanel>);
  expect([...end.container.querySelectorAll("[data-split-pane]")].map((el) => el.getAttribute("data-split-pane"))).toEqual(["main", "side"]);
});

it("工具栏在手机上：一行搜索框和“筛选”，筛选条件都在从底部升起的面板里，页面级操作放到底部操作栏", async () => {
  const kind = vi.fn();
  render(
    <ConfigProvider theme={{ token: { motion: false } }} button={{ autoInsertSpace: false }}>
      <Toolbar
        search={{ value: "", onChange: () => undefined, placeholder: "搜索主机" }}
        filters={[
          { key: "status", label: "状态", value: "a", onChange: () => undefined, options: [{ value: "a", label: "甲" }] },
          { key: "kind", label: "类型", value: undefined, onChange: kind, options: [{ value: "b", label: "乙" }] },
        ]}
        onRefresh={() => undefined}
        actions={<Button type="primary">新建</Button>}
      />
    </ConfigProvider>,
  );
  expect(screen.getByPlaceholderText("搜索主机")).toBeTruthy();
  expect(screen.queryByRole("combobox", { name: "状态" })).toBeNull();
  // 已选一项：按钮上标 1
  const open = screen.getByRole("button", { name: new RegExp(msg.common.filter) });
  expect(open.textContent).toContain("1");
  // 页面级操作在 body 下的底部操作栏里，<html> 挂上标记给内容区留出高度
  const bar = screen.getByRole("group", { name: msg.common.pageActions });
  expect(bar.parentElement).toBe(document.body);
  expect(within(bar).getByRole("button", { name: "新建" })).toBeTruthy();
  expect(document.documentElement.hasAttribute("data-hi-actionbar")).toBe(true);
  fireEvent.click(open);
  const sheet = await screen.findByRole("dialog");
  expect(within(sheet).getByRole("combobox", { name: "状态" })).toBeTruthy();
  expect(within(sheet).getByRole("combobox", { name: "类型" })).toBeTruthy();
  expect(within(sheet).getByRole("button", { name: msg.common.filterDone })).toBeTruthy();
  cleanup();
  expect(document.documentElement.hasAttribute("data-hi-actionbar")).toBe(false);
});

it("一页只有一条底部操作栏：先挂上的工具栏占用，后来的把操作排在自己那一行；inset 表格的工具栏不占", () => {
  render(
    <>
      <Toolbar actions={<button type="button">新建主机</button>} />
      <Toolbar actions={<button type="button">添加成员</button>} />
      <Toolbar inset actions={<button type="button">添加一行</button>} />
    </>,
  );
  const bar = screen.getByRole("group", { name: msg.common.pageActions });
  expect(within(bar).getByRole("button", { name: "新建主机" })).toBeTruthy();
  expect(within(bar).queryByRole("button", { name: "添加成员" })).toBeNull();
  expect(screen.getByRole("button", { name: "添加成员" }).closest("[role=toolbar]")).not.toBeNull();
  expect(screen.getByRole("button", { name: "添加一行" }).closest("[role=toolbar]")).not.toBeNull();
});

interface Row { id: string; name: string; ip: string }
interface Wide { id: string; name: string; a: string; b: string; c: string; d: string; e: string }
const COLUMNS: Column<Row>[] = [
  { key: "name", title: "主机名", dataIndex: "name" },
  { key: "ip", title: "地址", dataIndex: "ip" },
];

it("表格在手机上换成卡片：名称在上，各项“列名 值”，操作在卡片下面，项多时收起，分页用简洁样式", () => {
  const open = vi.fn();
  const columns: Column<Wide>[] = [
    { key: "name", title: "主机名", dataIndex: "name" },
    ...["a", "b", "c", "d", "e"].map((k) => ({ key: k, title: `列${k}`, dataIndex: k })),
    { key: "ops", title: "操作", render: () => <button type="button">编辑</button> },
  ];
  const view = render(
    <DataTable<Wide>
      columns={columns}
      rowKey={(r) => r.id}
      data={[{ id: "1", name: "web-01", a: "甲", b: "乙", c: "丙", d: "丁", e: "戊" }]}
      query={LOADED}
      empty={{ title: "没有主机" }}
      total={100}
      page={1}
      pageSize={20}
      onPageChange={() => undefined}
      onRow={() => ({ onClick: open })}
    />,
  );
  expect(view.container.querySelector(".ant-table")).toBeNull();
  const card = screen.getByText("web-01").closest("li") as HTMLElement;
  expect(within(card).getByText("web-01")).toBeTruthy();
  expect(within(card).getByText("列a")).toBeTruthy();
  expect(within(card).getByText("丁")).toBeTruthy();
  // 第 5 项收起，点“另有 1 项”展开
  expect(within(card).queryByText("戊")).toBeNull();
  fireEvent.click(within(card).getByRole("button", { name: new RegExp(msg.common.moreFields(1)) }));
  expect(within(card).getByText("戊")).toBeTruthy();
  // 操作在卡片里，点操作不触发整卡点击
  fireEvent.click(within(card).getByRole("button", { name: "编辑" }));
  expect(open).not.toHaveBeenCalled();
  fireEvent.click(within(card).getByText("web-01"));
  expect(open).toHaveBeenCalledTimes(1);
  expect(view.container.querySelector(".ant-pagination-simple")).not.toBeNull();
  cleanup();
  phone = false;
  const desk = render(
    <DataTable<Row>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={[{ id: "1", name: "web-01", ip: "10.0.0.1" }]}
      query={LOADED}
      empty={{ title: "没有主机" }}
      total={100}
      page={1}
      pageSize={20}
      onPageChange={() => undefined}
    />,
  );
  expect(desk.container.querySelector(".ant-table-cell-fix-left, .ant-table-cell-fix-start")).not.toBeNull();
  expect(desk.container.querySelector(".ant-pagination-simple")).toBeNull();
});

it("手机卡片能勾选：全选本页和单张卡的勾选都走表格的 selection", () => {
  const onChange = vi.fn();
  render(
    <DataTable<Row>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={[{ id: "1", name: "web-01", ip: "10.0.0.1" }, { id: "2", name: "web-02", ip: "10.0.0.2" }]}
      query={LOADED}
      empty={{ title: "没有主机" }}
      selection={{ selected: ["1"], onChange, actions: [] }}
    />,
  );
  const boxes = screen.getAllByRole("checkbox", { name: msg.common.selectRow });
  expect(boxes).toHaveLength(2);
  fireEvent.click(boxes[1]);
  expect(onChange).toHaveBeenLastCalledWith(["1", "2"]);
  fireEvent.click(screen.getByRole("checkbox", { name: msg.common.selectPage }));
  expect(onChange).toHaveBeenLastCalledWith(["1", "2"]);
});

it("手机上能排序的列改在筛选面板里选排序", async () => {
  const onSort = vi.fn();
  render(
    <DataTable<Row>
      columns={[{ key: "name", title: "主机名", dataIndex: "name", sortKey: "name" }, COLUMNS[1]]}
      rowKey={(r) => r.id}
      data={[{ id: "1", name: "web-01", ip: "10.0.0.1" }]}
      query={LOADED}
      empty={{ title: "没有主机" }}
      sort=""
      onSortChange={onSort}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: new RegExp(msg.common.filter) }));
  const sheet = await screen.findByRole("dialog");
  expect(within(sheet).getByRole("combobox", { name: msg.common.sortLabel })).toBeTruthy();
});

it("分区导航在手机上是横向一行链接：选中项带 aria-current，组之间有分隔，计数跟在名称后", () => {
  const groups = [
    { items: [{ key: "a", label: "概览", to: "/x/a" }, { key: "b", label: "成员", to: "/x/b", count: 3 }] },
    { title: "资源", items: [{ key: "c", label: "应用", to: "/x/c" }] },
  ];
  const view = render(<MemoryRouter><SectionNav label="对象分区" active="b" groups={groups} /></MemoryRouter>);
  const nav = screen.getByRole("navigation", { name: "对象分区" });
  expect(nav.querySelector(".ant-menu")).toBeNull();
  const links = screen.getAllByRole("link");
  expect(links.map((a) => a.getAttribute("href"))).toEqual(["/x/a", "/x/b", "/x/c"]);
  expect(screen.getByRole("link", { name: /成员/ }).getAttribute("aria-current")).toBe("page");
  expect(screen.getByRole("link", { name: /成员/ }).textContent).toBe("成员3");
  expect(nav.querySelectorAll("[aria-hidden]").length).toBe(1);
  view.unmount();
  phone = false;
  render(<MemoryRouter><SectionNav label="对象分区" active="b" groups={groups} /></MemoryRouter>);
  expect(screen.getByRole("navigation", { name: "对象分区" }).querySelector(".ant-menu")).not.toBeNull();
});

it("描述列表在手机上一律一列、标签在左", () => {
  const items = ["甲", "乙", "丙", "丁"].map((k) => ({ label: k, value: k + "值" }));
  const rows = () => document.querySelectorAll(".ant-descriptions-row").length;
  const view = render(<DescriptionList columns={4} items={items} />);
  // 横排一列：每项一行
  expect(rows()).toBe(4);
  expect(document.querySelectorAll(".ant-descriptions-item-container > .ant-descriptions-item-label").length).toBe(4);
  view.unmount();
  phone = false;
  render(<DescriptionList columns={4} items={items} />);
  // 竖排 4 列：一行标签、一行值
  expect(rows()).toBe(2);
});

it("侧栏列表在手机上收成一行选择器，点开从底部选，选完收回", async () => {
  const onSelect = vi.fn();
  render(
    <SideList
      label="标签"
      groups={[{ items: [{ key: "all", label: "全部标签", count: 13 }, { key: "db", label: "数据库连接", count: 5 }] }]}
      selected="all"
      onSelect={onSelect}
    />,
  );
  const picker = screen.getByRole("button", { name: /标签.*全部标签/ });
  expect(screen.queryByRole("button", { name: /数据库连接/ })).toBeNull();
  fireEvent.click(picker);
  const sheet = await screen.findByRole("dialog");
  fireEvent.click(within(sheet).getByRole("button", { name: /数据库连接/ }));
  expect(onSelect).toHaveBeenCalledWith("db");
});

it("分栏写了 phoneSideLabel 时，手机上侧栏默认收起成一行，点开再看", () => {
  render(<SplitPanel side={<div>目录树</div>} phoneSideLabel="主机分组"><div>主栏</div></SplitPanel>);
  const toggle = screen.getByRole("button", { name: "主机分组" });
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
  expect(screen.getByText("目录树").closest("[hidden]")).not.toBeNull();
  fireEvent.click(toggle);
  expect(screen.getByText("目录树").closest("[hidden]")).toBeNull();
});
