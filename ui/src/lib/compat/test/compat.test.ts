// 浏览器基线补丁（DESIGN.md 1.3）：在缺接口的环境里补上，行为与原生一致；复制在没有剪贴板接口时退回旧接口。
import { afterEach, describe, expect, it, vi } from "vitest";

type Saved = { target: object; key: PropertyKey; desc?: PropertyDescriptor };
const saved: Saved[] = [];
const remove = (target: object, key: PropertyKey) => {
  saved.push({ target, key, desc: Object.getOwnPropertyDescriptor(target, key) });
  Reflect.deleteProperty(target, key);
};

afterEach(() => {
  for (const { target, key, desc } of saved.splice(0).reverse()) {
    if (desc) Object.defineProperty(target, key, desc);
    else Reflect.deleteProperty(target, key);
  }
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.resetModules();
});

describe("polyfills", () => {
  it("补齐 Object.hasOwn、AbortSignal.any / timeout 与 throwIfAborted", async () => {
    const { installPolyfills } = await import("../polyfills");
    remove(Object, "hasOwn");
    remove(AbortSignal, "any");
    remove(AbortSignal, "timeout");
    remove(AbortSignal.prototype, "throwIfAborted");
    installPolyfills();

    expect(Object.hasOwn({ a: 1 }, "a")).toBe(true);
    expect(Object.hasOwn(Object.create({ a: 1 }), "a")).toBe(false);

    const idle = new AbortController();
    expect(() => idle.signal.throwIfAborted()).not.toThrow();
    idle.abort();
    expect(() => idle.signal.throwIfAborted()).toThrow();

    const a = new AbortController();
    const b = new AbortController();
    const any = AbortSignal.any([a.signal, b.signal]);
    expect(any.aborted).toBe(false);
    b.abort();
    expect(any.aborted).toBe(true);

    vi.useFakeTimers();
    try {
      const timeout = AbortSignal.timeout(50);
      expect(timeout.aborted).toBe(false);
      vi.advanceTimersByTime(60);
      expect(timeout.aborted).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });

  it("非安全上下文里补出 crypto.randomUUID，格式是 v4", async () => {
    const { installPolyfills } = await import("../polyfills");
    remove(crypto, "randomUUID");
    remove(Object.getPrototypeOf(crypto), "randomUUID");
    installPolyfills();
    const id = crypto.randomUUID();
    expect(id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
    expect(crypto.randomUUID()).not.toBe(id);
  });
});

describe("copyText", () => {
  it("有剪贴板接口时直接写入", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal("navigator", { clipboard: { writeText } });
    const { copyText } = await import("../clipboard");
    await expect(copyText("abc")).resolves.toBe(true);
    expect(writeText).toHaveBeenCalledWith("abc");
  });

  it("没有剪贴板接口（HTTP 访问）时退回 execCommand", async () => {
    vi.stubGlobal("navigator", {});
    const exec = vi.fn((command: string) => {
      const event = new Event("copy") as ClipboardEvent;
      Object.defineProperty(event, "clipboardData", { value: { setData: vi.fn() } });
      document.dispatchEvent(event);
      return command === "copy";
    });
    Object.defineProperty(document, "execCommand", { configurable: true, value: exec });
    try {
      const { copyText } = await import("../clipboard");
      await expect(copyText("abc")).resolves.toBe(true);
      expect(exec).toHaveBeenCalledWith("copy");
    } finally {
      Reflect.deleteProperty(document, "execCommand");
    }
  });

  it("两条路都不通时返回 false，由调用方提示手动复制", async () => {
    vi.stubGlobal("navigator", { clipboard: { writeText: vi.fn().mockRejectedValue(new Error("denied")) } });
    const { copyText } = await import("../clipboard");
    await expect(copyText("abc")).resolves.toBe(false);
  });
});
