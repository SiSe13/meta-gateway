import { describe, expect, it } from "vitest";
import { countActiveModelFilters } from "./modelFilters";

// 模型目录默认显示全部状态；只有筛选面板内的渠道和状态计入数量。
const idle = { channel: 0, status: "all" };

describe("countActiveModelFilters", () => {
  it("筛选面板内都是默认值时显示未筛选", () => {
    expect(countActiveModelFilters(idle)).toBe(0);
  });

  it("每个隐藏筛选条件只计数一次", () => {
    expect(countActiveModelFilters({ ...idle, channel: 7 })).toBe(1);
    expect(countActiveModelFilters({ ...idle, status: "enabled" })).toBe(1);
    expect(countActiveModelFilters({ channel: 7, status: "disabled" })).toBe(2);
  });

  it("把启用或停用状态视为真实筛选", () => {
    expect(countActiveModelFilters({ ...idle, status: "enabled" })).toBe(1);
    expect(countActiveModelFilters({ ...idle, status: "disabled" })).toBe(1);
  });
});
