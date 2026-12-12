// 交付管理纯辅助函数单元测试。
import { describe, expect, it } from "vitest";
import {
  extractRulePlaceholders,
  flattenStepTree,
  formatSpecQuantity,
  leafStepKeys,
  neighborSteps,
  parseSpecQuantity,
  parseVariableNames,
  projectStageProgress,
  tierOrder,
  unresolvedRuleVariables,
  type RawStepNode,
} from "../util";

const SAMPLE_TREE: RawStepNode[] = [
  { key: "scene_confirm", label: "场景确认", stage: "s1", description: "", dataSource: "", actionHint: "", status: "done", gateSatisfied: true },
  {
    key: "prepare",
    label: "准备",
    stage: "s2",
    description: "",
    dataSource: "",
    actionHint: "",
    status: "active",
    gateSatisfied: false,
    children: [
      { key: "version_scripts", label: "脚本", stage: "s2", description: "", dataSource: "", actionHint: "", status: "done", gateSatisfied: true },
      { key: "precheck", label: "预检", stage: "s2", description: "", dataSource: "", actionHint: "", status: "active", gateSatisfied: false },
    ],
  },
  { key: "accept", label: "验收", stage: "s3", description: "", dataSource: "", actionHint: "", status: "blocked", gateSatisfied: false, gateReason: "等待前序完成" },
];

describe("delivery/util", () => {
  it("flattens step tree with progress meta and computes leaf neighbors", () => {
    const flat = flattenStepTree(SAMPLE_TREE, (k) => `/step/${k}`);
    expect(flat.map((x) => [x.key, x.level, x.meta])).toEqual([
      ["scene_confirm", 1, undefined],
      ["prepare", 1, "1 / 2"],
      ["version_scripts", 2, undefined],
      ["precheck", 2, undefined],
      ["accept", 1, undefined],
    ]);
    expect(leafStepKeys(SAMPLE_TREE)).toEqual(["scene_confirm", "version_scripts", "precheck", "accept"]);
    expect(neighborSteps(SAMPLE_TREE, "precheck")).toEqual({ prev: "version_scripts", next: "accept" });
    expect(neighborSteps(SAMPLE_TREE, "scene_confirm")).toEqual({ prev: undefined, next: "version_scripts" });
  });

  it("computes stage progress and sorts tiers M1 < M2 < M3", () => {
    expect(projectStageProgress(4, "accepted", "accept")).toEqual({ total: 4, done: 4, failed: false, allOk: true });
    expect(projectStageProgress(3, "running", "precheck", SAMPLE_TREE)).toEqual({ total: 3, done: 1, failed: false, allOk: false });
    expect(["M3", "M1", "M2"].sort((a, b) => tierOrder(a) - tierOrder(b))).toEqual(["M1", "M2", "M3"]);
  });

  it("parses and formats structured CPU/memory quantities", () => {
    expect(parseSpecQuantity("500m", "m")).toEqual({ amount: 500, unit: "m" });
    expect(parseSpecQuantity("2", "core")).toEqual({ amount: 2, unit: "core" });
    expect(parseSpecQuantity("4Gi", "Gi")).toEqual({ amount: 4, unit: "Gi" });
    expect(formatSpecQuantity(500, "m")).toBe("500m");
    expect(formatSpecQuantity(2, "core")).toBe("2");
    expect(formatSpecQuantity(0, "Gi")).toBe("");
  });

  it("extracts rule placeholders and detects unresolved variables", () => {
    expect(extractRulePlaceholders("/releases/${product}/{{ version }}/pkg.tar.gz")).toEqual(["product", "version"]);
    expect(unresolvedRuleVariables("/a/${product}/${version}", "reg/${env}/img", ["product", "version"])).toEqual(["env"]);
    expect(parseVariableNames(["version", { name: "product" }, { key: "env" }, "version"])).toEqual(["version", "product", "env"]);
  });
});
