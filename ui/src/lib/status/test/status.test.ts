// @vitest-environment node
// W08 状态字典与公共取标签函数单测：核对已知值、大小写归并、空值、原型属性安全及缺值回退与开发环境控制台提示。
import { afterEach, describe, expect, it, vi } from "vitest";
import { msg } from "@/i18n";
import { isTerminal, labelOf, statusOf, statusOptions, type StatusDomain } from "..";

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllEnvs();
});

describe("statusOf 与 labelOf（W08 / DESIGN.md 5.11）", () => {
  it("所有状态域的文案键均有明确定义且不触发缺值提示", () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    for (const domain of Object.keys(msg.status) as StatusDomain[]) {
      const labels = msg.status[domain] as Record<string, string>;
      for (const [key, expectedLabel] of Object.entries(labels)) {
        const info = statusOf(domain, key);
        expect(info.label).toBe(expectedLabel);
        expect(["neutral", "processing", "success", "warning", "error"]).toContain(info.tone);
      }
    }
    expect(warn).not.toHaveBeenCalled();
  });

  it("状态字典缺值时按中性显示原值，并在开发环境控制台提示缺失域与编码", () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    expect(statusOf("execution", "brand_new_state")).toEqual({ tone: "neutral", label: "brand_new_state" });
    expect(warn).toHaveBeenCalledTimes(1);
    expect(warn.mock.calls[0]?.[0]).toContain("status.execution");
    expect(warn.mock.calls[0]?.[0]).toContain("brand_new_state");

    // 原型属性名不能误命中字典
    expect(statusOf("gatewayCall", "toString")).toEqual({ tone: "neutral", label: "toString" });
    expect(warn).toHaveBeenCalledTimes(2);
  });

  it("同一张表的同一个缺值只提示一次；换表或换值再提示", () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    for (let i = 0; i < 3; i++) expect(statusOf("execution", "warn_once_state").label).toBe("warn_once_state");
    expect(warn).toHaveBeenCalledTimes(1);
    statusOf("release", "warn_once_state");
    expect(warn).toHaveBeenCalledTimes(2);
    for (let i = 0; i < 3; i++) expect(labelOf({ shell: "Shell" }, "warn_once_label", "test.labels")).toBe("warn_once_label");
    expect(warn).toHaveBeenCalledTimes(3);
    expect(warn.mock.calls.map(([text]) => text)).toEqual([
      "[status] missing label in status.execution: warn_once_state",
      "[status] missing label in status.release: warn_once_state",
      "[status] missing label in test.labels: warn_once_label",
    ]);
  });

  it("正式构建不提示缺值，照样按中性显示原值", () => {
    vi.stubEnv("DEV", false);
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    expect(statusOf("execution", "prod_only_state")).toEqual({ tone: "neutral", label: "prod_only_state" });
    expect(labelOf({ shell: "Shell" }, "prod_only_label", "test.labels")).toBe("prod_only_label");
    expect(warn).not.toHaveBeenCalled();
  });

  it("空值或空白返回占位符且不触发缺值提示；已知值支持大小写归并", () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    expect(statusOf("gatewayCall", "")).toEqual({ tone: "neutral", label: msg.common.empty });
    expect(statusOf("gatewayCall", "   ")).toEqual({ tone: "neutral", label: msg.common.empty });
    expect(statusOf("gatewayCall", undefined)).toEqual({ tone: "neutral", label: msg.common.empty });
    expect(statusOf("gatewayCall", null)).toEqual({ tone: "neutral", label: msg.common.empty });
    expect(statusOf("gatewayCall", "FAIL")).toEqual({ tone: "error", label: "失败" });
    expect(statusOf("gatewayCall", "error")).toEqual({ tone: "error", label: "错误" });
    expect(warn).not.toHaveBeenCalled();
  });

  it("labelOf 对动作/类型/来源映射已知值，缺值原样返回并在开发环境控制台提示", () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    const map = { shell: "Shell", python: "Python" } as const;
    expect(labelOf(map, "shell", "ops.scriptType")).toBe("Shell");
    expect(labelOf(map, "PYTHON", "ops.scriptType")).toBe("Python");
    expect(labelOf(map, "", "ops.scriptType")).toBe(msg.common.empty);
    expect(labelOf(map, undefined, "ops.scriptType")).toBe(msg.common.empty);
    expect(warn).not.toHaveBeenCalled();

    expect(labelOf(map, "powershell", "ops.scriptType")).toBe("powershell");
    expect(warn).toHaveBeenCalledTimes(1);
    expect(warn.mock.calls[0]?.[0]).toContain("ops.scriptType");
    expect(warn.mock.calls[0]?.[0]).toContain("powershell");

    expect(labelOf(map, "constructor", "ops.scriptType")).toBe("constructor");
    expect(warn).toHaveBeenCalledTimes(2);

    // 交付台账对象形态含 database/external/k8s，避免 UI 透出英文原码
    expect(labelOf(msg.delivery.catalog.kind, "database", "delivery.targetKind")).toBe("数据库");
    expect(labelOf(msg.delivery.catalog.kind, "external", "delivery.targetKind")).toBe("外部");
    expect(labelOf(msg.delivery.catalog.kind, "k8s", "delivery.targetKind")).toBe("容器");
  });

  it("statusOptions 按字典生成筛选选项，isTerminal 正确区分终态与等待人工状态", () => {
    expect(statusOptions("auditOutcome", ["success", "failure", "denied"])).toEqual([
      { value: "success", label: "成功" },
      { value: "failure", label: "失败" },
      { value: "denied", label: "已拒绝" },
    ]);
    expect(isTerminal("execution", "succeeded")).toBe(true);
    expect(isTerminal("execution", "running")).toBe(false);
    expect(isTerminal("execution", "pending_manual_confirm")).toBe(false);
    expect(isTerminal("upgrade", "waiting")).toBe(false);
  });

  it("交付调测：还没调测和没配置检查项是两种状态（主路-8）", () => {
    expect(statusOf("check", "pending")).toEqual({ tone: "neutral", label: "未调测" });
    expect(statusOf("check", "unconfigured")).toEqual({ tone: "warning", label: "待配置" });
    expect(msg.delivery.run.check.pending).toBe(msg.status.check.pending);
  });

  it("新增堆栈命令作业、状态检查和脚本节点同步状态域全部归口 lib/status，环境角色支持三级代码", () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    expect(statusOf("stackCommandJob", "timeout")).toEqual({ tone: "warning", label: "超时" });
    expect(statusOf("stackCommandJob", "fail")).toEqual({ tone: "error", label: "失败" });
    expect(statusOf("stackCommandJob", "unknown")).toEqual({ tone: "neutral", label: "未知" });
    expect(statusOf("stackCheck", "missing")).toEqual({ tone: "neutral", label: "没有结果" });
    expect(statusOf("stackCheck", "running")).toEqual({ tone: "processing", label: "检查中" });
    expect(statusOf("scriptNodeSync", "included")).toEqual({ tone: "success", label: "含当前摘要" });
    expect(statusOf("scriptNodeSync", "stale")).toEqual({ tone: "warning", label: "回执已过期" });
    expect(statusOf("saltMaster", "ok")).toEqual({ tone: "success", label: "正常" });
    expect(statusOf("saltMaster", "configured")).toEqual({ tone: "neutral", label: "已登记" });
    expect(statusOf("saltMaster", "unknown")).toEqual({ tone: "neutral", label: "未知" });
    expect(statusOf("saltMaster", "fail")).toEqual({ tone: "error", label: "异常" });
    expect(statusOf("saltMaster", "offline")).toEqual({ tone: "error", label: "离线" });
    expect(labelOf(msg.shell.envRole, "manage", "shell.envRole")).toBe("环境管理员");
    expect(labelOf(msg.shell.envRole, "operate", "shell.envRole")).toBe("环境操作员");
    expect(labelOf(msg.shell.envRole, "read", "shell.envRole")).toBe("只读成员");
    expect(warn).not.toHaveBeenCalled();
  });
});
