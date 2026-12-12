// 发布与编排纯辅助函数单元测试。
import { describe, expect, it } from "vitest";
import {
  changeStateTone,
  defaultLocalStart,
  flowEventsToLogLines,
  hasWorkflowCycle,
  isValidSlug,
  releaseEventsToLogLines,
  releaseStatusTone,
} from "../util";

describe("release/util", () => {
  it("validates application and step slugs", () => {
    expect(isValidSlug("billing-api_1")).toBe(true);
    expect(isValidSlug("0app")).toBe(true);
    expect(isValidSlug("-bad")).toBe(false);
    expect(isValidSlug("has space")).toBe(false);
  });

  it("detects DAG dependency cycles in workflow steps", () => {
    expect(
      hasWorkflowCycle([
        { key: "a", after: [] },
        { key: "b", after: ["a"] },
        { key: "c", after: ["a", "b"] },
      ]),
    ).toBe(false);

    expect(
      hasWorkflowCycle([
        { key: "a", after: ["c"] },
        { key: "b", after: ["a"] },
        { key: "c", after: ["b"] },
      ]),
    ).toBe(true);
  });

  it("formats local schedule start time without using toISOString", () => {
    const base = new Date(2026, 11, 12, 8, 15, 0);
    expect(defaultLocalStart(45, base)).toBe("2026-12-12T09:00");
  });

  it("maps status tones and release/workflow events to log lines", () => {
    expect(releaseStatusTone("succeeded")).toBe("success");
    expect(releaseStatusTone("failed")).toBe("error");
    expect(changeStateTone("paused")).toBe("warning");

    const rLines = releaseEventsToLogLines([{ seq: "1", kind: "task", status: "failed", progress: 50, message: "timeout", nodeId: "n1" }]);
    expect(rLines[0]?.level).toBe("error");
    expect(rLines[0]?.text).toContain("50%");

    const fLines = flowEventsToLogLines([{ seq: 2, step: "s1", action: "cancel", actor: "alice", reason: "stop" }]);
    expect(fLines[0]?.level).toBe("warn");
  });
});
