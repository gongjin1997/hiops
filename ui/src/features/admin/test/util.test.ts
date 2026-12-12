// @vitest-environment node
// 系统管理分组纯辅助函数单测：环境三档级别映射、令牌健康度、强临时密码生成、多行列表与字节格式化。
import { describe, expect, it } from "vitest";
import {
  computeTokenHealth,
  formatBytes,
  generateTempPassword,
  integrationTone,
  normalizeEnvRole,
  parseLineList,
  tokenHealthTone,
} from "../util";

describe("系统管理辅助函数", () => {
  it("将后端环境角色正确归入三档环境级别", () => {
    expect(normalizeEnvRole("admin")).toBe("admin");
    expect(normalizeEnvRole("operator")).toBe("operator");
    expect(normalizeEnvRole("viewer")).toBe("viewer");
    expect(normalizeEnvRole("auditor")).toBe("viewer");
    expect(normalizeEnvRole(undefined)).toBe("viewer");
  });

  it("正确映射集成状态到视觉语义色", () => {
    expect(integrationTone("configured_tested")).toBe("success");
    expect(integrationTone("configured_untested")).toBe("warning");
    expect(integrationTone("test_failed")).toBe("error");
    expect(integrationTone("unconfigured")).toBe("neutral");
  });

  it("正确判定访问令牌的有效、即将到期、已过期与已吊销状态", () => {
    const now = Date.UTC(2026, 11, 12, 0, 0, 0);
    expect(computeTokenHealth("2027-01-01T00:00:00Z", "2026-12-01T00:00:00Z", now)).toBe("revoked");
    expect(computeTokenHealth("2026-12-11T00:00:00Z", null, now)).toBe("expired");
    expect(computeTokenHealth("2026-12-15T00:00:00Z", null, now)).toBe("expiring");
    expect(computeTokenHealth("2027-06-01T00:00:00Z", null, now)).toBe("active");
    expect(tokenHealthTone("expiring")).toBe("warning");
    expect(tokenHealthTone("expired")).toBe("error");
  });

  it("生成的临时密码满足 12-128 位且包含大写、小写、数字、符号四类字符", () => {
    const pwd = generateTempPassword(16);
    expect(pwd.length).toBe(16);
    expect(/[A-Z]/.test(pwd)).toBe(true);
    expect(/[a-z]/.test(pwd)).toBe(true);
    expect(/[0-9]/.test(pwd)).toBe(true);
    expect(/[^A-Za-z0-9]/.test(pwd)).toBe(true);
  });

  it("多行列表解析自动去空白与去重", () => {
    expect(parseLineList(" 10.0.0.1 \n10.0.0.2, 10.0.0.1\r\n\nexample.com ")).toEqual([
      "10.0.0.1",
      "10.0.0.2",
      "example.com",
    ]);
  });

  it("字节数格式化清晰准确", () => {
    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(512)).toBe("512 B");
    expect(formatBytes(2048)).toBe("2.0 KiB");
    expect(formatBytes(5 * 1024 * 1024)).toBe("5.0 MiB");
  });
});
