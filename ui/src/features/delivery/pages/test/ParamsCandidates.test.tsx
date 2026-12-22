// W09 回归测试：工程参数部署规划目标环境接入 RemoteSelect /deployment-targets 候选，服务参数与证书服务字段提供已知服务候选并保留 G05 表单绑定与自定义兼容。
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { App, ConfigProvider } from "antd";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { msg } from "@/i18n";
import { candidates as C } from "@/i18n/zh-CN/features/candidates";
import { authKeys } from "@/lib/auth";
import { envKeys } from "@/lib/env";
import { deliveryKeys } from "../../api";
import R from "../../planMessages.json";
import { ParamsPage } from "../ParamsPage";
import { ConfirmProvider } from "@/foundation";

const P = msg.delivery.params;

type WriteReq = { method: string; path: string; body: Record<string, unknown> };

function mount(options: {
  tab?: "plan" | "environment" | "service" | "spec" | "certs";
  grants?: string[];
  withBinding?: boolean;
  withVersion?: boolean;
  withCustomParams?: boolean;
  targetsStatus?: number;
} = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } } });
  const env = "lab";
  const perms = options.grants ?? ["delivery.param:read", "delivery.param:write", "cmdb.asset:read", "env.settings:read"];
  const hasCustom = options.withCustomParams !== false;
  for (const e of ["lab", "prod"]) {
    qc.setQueryData(authKeys.navigation(e), { environmentId: e, permissions: perms, platformPermissions: [], envPermissions: perms });
    qc.setQueryData(deliveryKeys.envVersions(e), options.withVersion === false ? [] : [{ id: "pv-1", product: "erp", version: "1.0.0" }]);
    qc.setQueryData(deliveryKeys.sitePlan(e, "erp", "pv-1"), {
      envId: e,
      product: "erp",
      versionId: "pv-1",
      bindings: options.withBinding
        ? [{ product: "erp", serviceName: "order-api", targetEnvironment: "legacy-zone", hosts: [], replicas: 2 }]
        : [],
      parameters: [],
      certificates: [],
    });
    qc.setQueryData(deliveryKeys.globalParams(e), hasCustom ? [{ id: "gp-1", appid: e, key: "SITE_TAG", value: "blue", sensitive: false, hasValue: true, updatedAt: "" }] : []);
    qc.setQueryData(
      deliveryKeys.serviceParams(e),
      hasCustom
        ? [
            { id: "sp-1", appid: e, mapping: "custom-stack", key: "LOG_LEVEL", value: "info", sensitive: false, hasValue: true, updatedAt: "" },
            { id: "sp-2", appid: e, mapping: "auth-svc", key: "JWT_SECRET", value: "", sensitive: true, hasValue: true, updatedAt: "" },
          ]
        : [],
    );
    qc.setQueryData(deliveryKeys.certs(e), []);
  }
  qc.setQueryData(authKeys.me, { user: { id: "u1", isAdmin: true } });
  qc.setQueryData(envKeys.list, [{ id: "lab", name: "测试环境" }, { id: "prod", name: "生产环境" }]);
  qc.setQueryData(deliveryKeys.version("pv-1"), {
    id: "pv-1",
    product: "erp",
    version: "1.0.0",
    services: [
      { name: "order-api", tier: "M2", deployMode: "template", defaultReplicas: 2 },
      { name: "auth-svc", tier: "M1", deployMode: "template", defaultReplicas: 1 },
    ],
    parameters: [],
  });

  const reads: string[] = [];
  const writes: WriteReq[] = [];
  let forceTargets403 = options.targetsStatus === 403;
  let forcePlan422Field: { field: string; message: string } | null = null;

  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const url = new URL(input, "http://localhost");
    const path = url.pathname + url.search;
    if (method === "GET") {
      reads.push(path);
      if (url.pathname.endsWith("/deployment-targets")) {
        if (forceTargets403) {
          return Response.json({ error: { code: "FORBIDDEN", message: "denied" } }, { status: 403 });
        }
        const cursor = url.searchParams.get("cursor") ?? "";
        const q = url.searchParams.get("q") ?? "";
        if (url.pathname.includes("/environments/prod/")) {
          return Response.json({ items: [{ id: "prod-only", name: "生产专有目标", disabled: false }], nextCursor: "" });
        }
        if (q === "east") {
          return Response.json({ items: [{ id: "east", name: "东区集群", description: "受保护目标", disabled: false }], nextCursor: "" });
        }
        if (!cursor) {
          return Response.json({
            items: [
              { id: "staging", name: "预发布", disabled: false },
              { id: "archived-target", name: "已归档目标", disabled: true, disabledReason: "目标已停用" },
            ],
            nextCursor: "tgt-page-2",
          });
        }
        return Response.json({ items: [{ id: "east", name: "东区集群", description: "受保护目标", disabled: false }], nextCursor: "" });
      }
      return Response.json({ items: [] });
    }
    const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
    writes.push({ method, path, body });
    if (forcePlan422Field && url.pathname.endsWith("/site/plan")) {
      return Response.json(
        { error: { code: "VALIDATION_FAILED", message: forcePlan422Field.message, details: { fields: [forcePlan422Field] } } },
        { status: 422 },
      );
    }
    if (url.pathname.endsWith("/delivery/params/services") && body.key === "bad key!") {
      return Response.json(
        { error: { code: "VALIDATION_FAILED", message: "参数名格式不正确", details: { fields: [{ field: "key", message: "参数名格式不正确" }] } } },
        { status: 422 },
      );
    }
    return Response.json({ id: "saved-1", ...body }, { status: method === "POST" ? 201 : 200 });
  }));

  const router = createMemoryRouter(
    [{ path: "/console/env/:env/delivery/params/:tab", element: <ParamsPage /> }],
    { initialEntries: [`/console/env/${env}/delivery/params/${options.tab ?? "plan"}`] },
  );
  render(
    <ConfigProvider button={{ autoInsertSpace: false }} theme={{ token: { motion: false } }}>
      <App>
        <QueryClientProvider client={qc}>
          <ConfirmProvider>
            <RouterProvider router={router} />
          </ConfirmProvider>
        </QueryClientProvider>
      </App>
    </ConfigProvider>,
  );
  return {
    qc,
    router,
    reads,
    writes,
    setTargets403: (v: boolean) => { forceTargets403 = v; },
    setPlan422Field: (f: { field: string; message: string } | null) => { forcePlan422Field = f; },
  };
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((el) => style(el));
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("P5-25 W09 工程参数部署规划与服务候选回归", () => {
  it("仅调规格沿用版本默认实例数，未选目标不代填生产环境", async () => {
    const { writes } = mount({ tab: "spec" });
    const row = (await screen.findByText("order-api")).closest("tr")!;
    fireEvent.click(within(row).getByRole("button", { name: P.editSpec }));
    const dialog = await screen.findByRole("dialog");
    const amount = within(dialog).getByRole("spinbutton", { name: P.specCpuApply });
    fireEvent.change(amount, { target: { value: "375" } });
    await within(dialog).findByText(/750m/);
    fireEvent.click(within(dialog).getByRole("button", { name: msg.common.save }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0].body).toMatchObject({ product: "erp", versionId: "pv-1",
      bindings: [{ serviceName: "order-api", replicas: 2, targetEnvironment: "", spec: { cpuApply: "375m" } }] });
  });

  it("现场时区显示并保存已有证书，只读用户没有登记或编辑按钮", async () => {
    const cert = { id: "cert1", name: "test-ca", subject: "CN=example.invalid", serviceName: "order-api",
      expiresAt: "2030-02-01T01:02:03Z", daysRemaining: 90, expiryStatus: "ok", updatedAt: "2026-09-10T01:02:03Z" };
    const { qc, writes } = mount({ tab: "certs" });
    act(() => {
      qc.setQueryData(authKeys.bootstrap, { site: { timezone: "Asia/Shanghai" } });
      qc.setQueryData(deliveryKeys.certs("lab"), [cert]);
    });
    fireEvent.click(await screen.findByRole("button", { name: msg.common.edit }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(R.editCert)).toBeTruthy();
    expect((dialog.querySelector("#expiresAt") as HTMLInputElement).value).toBe("2030-02-01 09:02:03");
    fireEvent.click(within(dialog).getByRole("button", { name: msg.common.save }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0].body).toMatchObject({ id: cert.id, name: cert.name, expiresAt: "2030-02-01T01:02:03.000Z" });
    cleanup();
    const viewer = mount({ tab: "certs", grants: ["delivery.param:read"] });
    act(() => { viewer.qc.setQueryData(deliveryKeys.certs("lab"), [cert]); });
    await screen.findByText(cert.name);
    expect(screen.queryByRole("button", { name: P.addCert })).toBeNull();
    expect(screen.queryByRole("button", { name: msg.common.edit })).toBeNull();
  });

  it("部署规划目标环境从 /deployment-targets 分页检索选择并按 slug 提交，不静默预填 production，禁用项不可选", async () => {
    const { reads, writes } = mount({ tab: "plan", withBinding: false });

    const editBtns = await screen.findAllByRole("button", { name: P.editBinding });
    fireEvent.click(editBtns[0]!);
    const dialog = await screen.findByRole("dialog");

    // 未规划服务不静默预填 production，展开下拉前不发请求
    expect(within(dialog).queryByText("production")).toBeNull();
    expect(reads.some((r) => r.includes("/deployment-targets"))).toBe(false);

    const targetInput = document.getElementById("targetEnvironment") as HTMLInputElement;
    fireEvent.mouseDown(targetInput);
    expect(await screen.findByRole("option", { name: "预发布" })).toBeTruthy();
    expect(screen.getByText("目标已停用")).toBeTruthy();
    const disabledOpt = document.querySelector('.ant-select-item-option[title="已归档目标"]') as HTMLElement;
    expect(disabledOpt?.getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(disabledOpt);

    // 游标翻页并选中第二页受保护目标
    fireEvent.click(await screen.findByRole("button", { name: msg.common.select.more }));
    await waitFor(() => expect(document.querySelector('.ant-select-item-option[title="东区集群"]')).toBeTruthy());
    fireEvent.click(document.querySelector('.ant-select-item-option[title="东区集群"]') as HTMLElement);

    fireEvent.click(within(dialog).getByRole("button", { name: msg.common.save }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]!.method).toBe("PUT");
    expect(writes[0]!.path).toBe("/api/v1/environments/lab/site/plan");
    expect(writes[0]!.body).toMatchObject({
      product: "erp",
      versionId: "pv-1",
      bindings: [expect.objectContaining({ serviceName: "order-api", targetEnvironment: "east" })],
    });
  });

  it("部署规划只能直接选目标主机，表格和修改框里都没有没接通的动态分组（D79）", async () => {
    mount({ tab: "plan", withBinding: true });
    fireEvent.click((await screen.findAllByRole("button", { name: P.editBinding }))[0]!);
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(P.hosts)).toBeTruthy();
    expect(screen.queryAllByText("动态分组")).toHaveLength(0);
  });

  it("保存部署规划后工程详情要重读，不留着旧的“还没选目标主机”（D80）", async () => {
    const { qc, writes } = mount({ tab: "plan", withBinding: true });
    const project = deliveryKeys.project("lab", "p1");
    act(() => { qc.setQueryData(project, { id: "p1", unplannedServices: ["order-api"] }); });
    fireEvent.click((await screen.findAllByRole("button", { name: P.editBinding }))[0]!);
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: msg.common.save }));
    await waitFor(() => expect(writes).toHaveLength(1));
    await waitFor(() => expect(qc.getQueryState(project)?.isInvalidated).toBe(true));
  });

  it("缺少 env.settings:read 时回显既有目标且零越权请求，403 与切环境清空陈旧候选", async () => {
    const { qc, router, reads, setTargets403 } = mount({
      tab: "plan",
      withBinding: true,
      grants: ["delivery.param:read", "delivery.param:write", "cmdb.asset:read"],
    });

    const editBtns = await screen.findAllByRole("button", { name: P.editBinding });
    fireEvent.click(editBtns[0]!);
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("legacy-zone")).toBeTruthy();

    fireEvent.mouseDown(document.getElementById("targetEnvironment")!);
    expect(await screen.findByText(C.forbidden)).toBeTruthy();
    expect(reads.some((r) => r.includes("/deployment-targets"))).toBe(false);

    // 授予 env.settings:read 后读出测试环境目标，再模拟服务端 403 与切环境清空旧候选
    const beforeInput = document.getElementById("targetEnvironment");
    await act(async () => {
      qc.setQueryData(authKeys.navigation("lab"), {
        environmentId: "lab",
        permissions: ["delivery.param:read", "delivery.param:write", "cmdb.asset:read", "env.settings:read"],
        platformPermissions: [],
        envPermissions: ["delivery.param:read", "delivery.param:write", "cmdb.asset:read", "env.settings:read"],
      });
    });
    await waitFor(() => expect(screen.queryByText(C.forbidden)).toBeNull());
    expect(document.getElementById("targetEnvironment")).not.toBe(beforeInput);
    fireEvent.mouseDown(document.getElementById("targetEnvironment")!);
    expect(await screen.findByText("预发布")).toBeTruthy();

    // 翻页遇到服务端 403 立刻清空前页陈旧候选并提示无权限
    setTargets403(true);
    fireEvent.click(await screen.findByRole("button", { name: msg.common.select.more }));
    expect(await screen.findByText(C.forbidden)).toBeTruthy();
    expect(screen.queryByText("预发布")).toBeNull();

    // 撤销本地 env.settings:read 后立刻回到阻断态，不再发越权请求
    const countBeforeRevoke = reads.filter((r) => r.includes("/deployment-targets")).length;
    setTargets403(false);
    await act(async () => {
      qc.setQueryData(authKeys.navigation("lab"), {
        environmentId: "lab",
        permissions: ["delivery.param:read", "delivery.param:write", "cmdb.asset:read"],
        platformPermissions: [],
        envPermissions: ["delivery.param:read", "delivery.param:write", "cmdb.asset:read"],
      });
    });
    fireEvent.mouseDown(document.getElementById("targetEnvironment")!);
    expect(await screen.findByText(C.forbidden)).toBeTruthy();
    expect(reads.filter((r) => r.includes("/deployment-targets")).length).toBe(countBeforeRevoke);

    await act(async () => {
      qc.setQueryData(authKeys.navigation("prod"), {
        environmentId: "prod",
        permissions: ["delivery.param:read", "delivery.param:write", "cmdb.asset:read", "env.settings:read"],
        platformPermissions: [],
        envPermissions: ["delivery.param:read", "delivery.param:write", "cmdb.asset:read", "env.settings:read"],
      });
      await router.navigate("/console/env/prod/delivery/params/plan");
    });
    const prodEditBtns = await screen.findAllByRole("button", { name: P.editBinding });
    fireEvent.click(prodEditBtns[0]!);
    fireEvent.mouseDown(document.getElementById("targetEnvironment")!);
    expect(await screen.findByText("生产专有目标")).toBeTruthy();
    expect(screen.queryByText("预发布")).toBeNull();
  });

  it("部署规划抽屉保留 G05 bindings[0].targetEnvironment 422 字段定位且保留已选目标，并支持按关键字检索", async () => {
    const { reads, writes, setPlan422Field } = mount({ tab: "plan", withBinding: false });

    const editBtns = await screen.findAllByRole("button", { name: P.editBinding });
    fireEvent.click(editBtns[0]!);
    const dialog = await screen.findByRole("dialog");

    const targetInput = document.getElementById("targetEnvironment") as HTMLInputElement;
    fireEvent.mouseDown(targetInput);
    expect(await screen.findByText("预发布")).toBeTruthy();
    fireEvent.change(targetInput, { target: { value: "east" } });
    await waitFor(() => expect(reads.some((r) => r.includes("/deployment-targets") && r.includes("q=east"))).toBe(true));
    expect(reads.filter((r) => r.includes("q=east")).every((r) => !r.includes("cursor="))).toBe(true);
    await waitFor(() => expect(document.querySelector('.ant-select-item-option[title="东区集群"]')).toBeTruthy());
    fireEvent.click(document.querySelector('.ant-select-item-option[title="东区集群"]') as HTMLElement);

    setPlan422Field({ field: "bindings[0].targetEnvironment", message: "目标环境尚未完成接入" });
    fireEvent.click(within(dialog).getByRole("button", { name: msg.common.save }));
    await waitFor(() => expect(writes).toHaveLength(1));
    await waitFor(() => {
      const explain = document.querySelector(".ant-form-item-explain-error");
      expect(explain?.textContent).toContain("目标环境尚未完成接入");
    });
    expect(dialog.querySelector('.ant-select-content[title="东区集群"]')).toBeTruthy();
  });

  it("服务参数抽屉与证书抽屉均提供已知服务候选选择，同时保留无版本自定义资源栈输入能力", async () => {
    const { writes } = mount({ tab: "service", withVersion: true });

    // 1. 服务参数抽屉：可选产品版本服务（auth-svc）和已有映射（custom-stack）
    fireEvent.click(await screen.findByRole("button", { name: P.addParam }));
    const svcDialog = await screen.findByRole("dialog");
    const mappingInput = document.getElementById("mapping") as HTMLInputElement;
    fireEvent.change(mappingInput, { target: { value: "" } });
    fireEvent.mouseDown(mappingInput);
    await waitFor(() => expect(document.querySelector('.ant-select-item-option[title="auth-svc"]')).toBeTruthy());
    expect(document.querySelector('.ant-select-item-option[title="custom-stack"]')).toBeTruthy();
    fireEvent.click(document.querySelector('.ant-select-item-option[title="auth-svc"]') as HTMLElement);
    // 422 校验失败时走 useAction onError 标错并保留候选值，不抛出未捕获 Promise 拒绝
    fireEvent.change(document.getElementById("key")!, { target: { value: "bad key!" } });
    fireEvent.change(document.getElementById("value")!, { target: { value: "8080" } });
    fireEvent.click(within(svcDialog).getByRole("button", { name: msg.common.save }));
    await waitFor(() => {
      const explain = svcDialog.querySelector(".ant-form-item-explain-error");
      expect(explain?.textContent).toContain("参数名格式不正确");
    });
    expect(mappingInput.value).toBe("auth-svc");

    fireEvent.change(document.getElementById("key")!, { target: { value: "APP_PORT" } });
    fireEvent.click(within(svcDialog).getByRole("button", { name: msg.common.save }));

    await waitFor(() => expect(writes).toHaveLength(2));
    expect(writes[1]!.path).toBe("/api/v1/environments/lab/delivery/params/services");
    expect(writes[1]!.body).toMatchObject({ mapping: "auth-svc", key: "APP_PORT", value: "8080" });

    // 2. 证书抽屉：可从已知服务候选中点选关联服务
    fireEvent.click(screen.getByRole("tab", { name: new RegExp(P.tabs.certs) }));
    fireEvent.click(await screen.findByRole("button", { name: P.addCert }));
    await screen.findByRole("dialog");
    const certSvcInput = document.getElementById("serviceName") as HTMLInputElement;
    fireEvent.mouseDown(certSvcInput);
    await waitFor(() => expect(document.querySelector('.ant-select-item-option[title="order-api"]')).toBeTruthy());
    fireEvent.click(document.querySelector('.ant-select-item-option[title="order-api"]') as HTMLElement);
    expect(certSvcInput.value).toBe("order-api");

    // 3. 无产品版本时，服务参数仍可手填自定义资源栈标识保存
    cleanup();
    const noVer = mount({ tab: "service", withVersion: false });
    fireEvent.click(await screen.findByRole("button", { name: P.addParam }));
    const customDialog = await screen.findByRole("dialog");
    fireEvent.change(document.getElementById("mapping")!, { target: { value: "edge-gateway" } });
    fireEvent.change(document.getElementById("key")!, { target: { value: "WORKERS" } });
    fireEvent.change(document.getElementById("value")!, { target: { value: "4" } });
    fireEvent.click(within(customDialog).getByRole("button", { name: msg.common.save }));
    await waitFor(() => expect(noVer.writes).toHaveLength(1));
    expect(noVer.writes[0]!.body).toMatchObject({ mapping: "edge-gateway", key: "WORKERS", value: "4" });
  });

  it("单表页签将工具栏收进 DataTable 消除嵌套纵滚，双表页签走 auto 高度且输入搜索不失焦", async () => {
    const singleCases: Array<{ tab: "plan" | "environment" | "service" | "spec"; withVersion: boolean; withCustomParams: boolean }> = [
      { tab: "plan", withVersion: true, withCustomParams: false },
      { tab: "spec", withVersion: true, withCustomParams: false },
      { tab: "service", withVersion: true, withCustomParams: false },
      { tab: "environment", withVersion: true, withCustomParams: false },
      { tab: "service", withVersion: false, withCustomParams: true },
      { tab: "environment", withVersion: false, withCustomParams: true },
    ];
    for (const c of singleCases) {
      cleanup();
      mount(c);
      const cardBody = document.querySelector(".ant-card-body") as HTMLElement;
      expect(cardBody).toBeTruthy();
      expect(cardBody.children).toHaveLength(1);
      const frame = cardBody.firstElementChild as HTMLElement;
      expect(frame.className).toMatch(/fill/);
      expect(frame.querySelector(".hi-table-card")).toBeTruthy();
    }

    // 双表场景（既有版本参数又有自定义参数）：内部表格置于 auto 高度容器，不带 fill 独立纵滚，且输入搜索过滤至 0 项不卸载工具栏
    for (const tab of ["service", "environment"] as const) {
      cleanup();
      mount({ tab, withVersion: true, withCustomParams: true });
      const wraps = [...document.querySelectorAll<HTMLElement>(".hi-table-card")];
      expect(wraps).toHaveLength(2);
      for (const wrap of wraps) {
        expect(wrap.parentElement?.className ?? "").not.toMatch(/fill/);
      }
      if (tab === "service") {
        // 敏感服务参数行（查看明文 + 修改 + 删除）按 max={2} 收敛为 1 个主操作 + 更多菜单，保持 1280 宽下无横向溢出且 3 项操作均可达
        const sensitiveRow = screen.getByText("JWT_SECRET").closest("tr") as HTMLElement;
        expect(within(sensitiveRow).getByRole("button", { name: P.reveal })).toBeTruthy();
        expect(within(sensitiveRow).queryByRole("button", { name: P.edit })).toBeNull();
        fireEvent.click(within(sensitiveRow).getByRole("button", { name: msg.common.more }));
        const menu = await screen.findByRole("menu");
        expect(within(menu).getByText(P.edit)).toBeTruthy();
        expect(within(menu).getByText(msg.common.delete)).toBeTruthy();
      }
      const searchBox = screen.getByPlaceholderText(P.search) as HTMLInputElement;
      searchBox.focus();
      expect(document.activeElement).toBe(searchBox);
      fireEvent.change(searchBox, { target: { value: "no-match-keyword" } });
      await waitFor(() => expect(document.querySelectorAll(".hi-table-card")).toHaveLength(1));
      expect(document.activeElement).toBe(searchBox);
    }
  });

  it("D-02 版本参数没填时用同名自定义参数预填，标出未保存，修改框带上预填值", async () => {
    const { qc } = mount({ tab: "environment" });
    await act(async () => {
      qc.setQueryData(deliveryKeys.version("pv-1"), {
        id: "pv-1", product: "erp", version: "1.0.0",
        services: [{ name: "order-api", tier: "M2", deployMode: "template", defaultReplicas: 2 }],
        parameters: [{ key: "SITE_TAG", scope: "environment", type: "string", required: true }],
      });
      qc.setQueryData(deliveryKeys.sitePlan("lab", "erp", "pv-1"), {
        envId: "lab", product: "erp", versionId: "pv-1", bindings: [], parameters: [], certificates: [],
        suggestions: [{ key: "SITE_TAG", scope: "environment", value: "blue", source: "environment" }],
      });
    });
    expect(await screen.findByText(P.twoStoresNote)).toBeTruthy();
    const tag = await screen.findByText(P.suggested);
    const row = tag.closest("tr") as HTMLElement;
    expect(within(row).getByText("blue")).toBeTruthy();
    fireEvent.click(within(row).getByRole("button", { name: P.edit }));
    const dialog = await screen.findByRole("dialog");
    expect((within(dialog).getByRole("textbox") as HTMLInputElement).value).toBe("blue");
  });

  it("没填的参数写明用版本默认值，必填又没有默认值的标警告，一次只保存一个", async () => {
    const { qc, writes } = mount({ tab: "environment", withCustomParams: false });
    await act(async () => {
      qc.setQueryData(deliveryKeys.version("pv-1"), {
        id: "pv-1", product: "erp", version: "1.0.0",
        services: [{ name: "order-api", tier: "M2", deployMode: "template", defaultReplicas: 2 }],
        parameters: [
          { key: "SITE_TAG", scope: "environment", type: "string", required: true },
          { key: "DB_PASSWORD", scope: "environment", type: "secret", required: true, sensitive: true },
          { key: "PORT", scope: "environment", type: "int", required: true, defaultValue: "8080" },
          { key: "LEVEL", scope: "environment", type: "string", required: false, defaultValue: "info" },
          { key: "NOTE", scope: "environment", type: "string", required: false },
        ],
      });
      qc.setQueryData(deliveryKeys.sitePlan("lab", "erp", "pv-1"), {
        envId: "lab", product: "erp", versionId: "pv-1", bindings: [], certificates: [],
        parameters: [{ key: "LEVEL", scope: "environment", sensitive: false, hasValue: false }],
      });
    });
    const row = async (key: string) => within((await screen.findByText(key)).closest("tr") as HTMLElement);
    expect((await row("SITE_TAG")).getByText(P.requiredNotSet)).toBeTruthy();
    expect((await row("DB_PASSWORD")).getByText(P.requiredNotSet)).toBeTruthy();
    expect((await row("NOTE")).getByText(P.notSet)).toBeTruthy();
    for (const [key, value] of [["PORT", "8080"], ["LEVEL", "info"]]) {
      const r = await row(key!);
      expect(r.getByText(value!)).toBeTruthy();
      expect(r.getByText(P.versionDefault)).toBeTruthy();
    }
    fireEvent.click((await row("PORT")).getByRole("button", { name: P.edit }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(P.defaultHelp("8080"))).toBeTruthy();
    fireEvent.change(within(dialog).getByRole("textbox"), { target: { value: "9090" } });
    fireEvent.click(within(dialog).getByRole("button", { name: msg.common.save }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]!.body).toEqual({ product: "erp", versionId: "pv-1",
      parameters: [{ key: "PORT", scope: "environment", service: "", value: "9090", sensitive: false }] });
  });
});
