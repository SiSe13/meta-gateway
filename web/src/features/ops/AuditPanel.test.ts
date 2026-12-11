import { describe, expect, it } from "vitest";
import { translate } from "../../i18n";
import {
  auditActionLabel,
  auditActorLabel,
  auditOutcomeStatus,
  auditResourceLabel,
} from "./AuditPanel";

describe("system log outcome status", () => {
  it("maps audit failures to the localized failed status", () => {
    expect(auditOutcomeStatus("failure")).toBe("failed");
    expect(auditOutcomeStatus("success")).toBe("success");
  });
});

describe("system log action labels", () => {
  it("explains common model discovery and admin actions", () => {
    expect(auditActionLabel("admin.discovery.refresh", (key) => translate("zh-CN", key))).toBe(
      "同步渠道模型",
    );
    expect(auditActionLabel("admin.discovery.create", (key) => translate("zh-CN", key))).toBe(
      "创建模型发现任务",
    );
    expect(auditActionLabel("admin.admin.create", (key) => translate("zh-CN", key))).toBe(
      "创建管理员",
    );
    expect(auditActionLabel("team.user.concurrency", (key) => translate("zh-CN", key))).toBe(
      "调整成员并发上限",
    );
    expect(auditActionLabel("self_update.apply", (key) => translate("zh-CN", key))).toBe(
      "执行服务端更新",
    );
  });

  it("translates standard admin resources and verbs", () => {
    expect(auditActionLabel("admin.site.create", (key) => translate("zh-CN", key))).toBe(
      "创建：站点",
    );
  });

  it("preserves unfamiliar action codes rather than guessing", () => {
    expect(auditActionLabel("future.unknown.operation", (key) => translate("zh-CN", key))).toBe(
      "future.unknown.operation",
    );
  });
});

describe("system log actor and resource labels", () => {
  const t = (key: string) => translate("zh-CN", key);

  it("shows the resolved operator and channel names with their IDs", () => {
    expect(
      auditActorLabel({ actor_kind: "user", actor_id: 7, actor_name: "张三" } as never, t),
    ).toBe("张三");
    expect(
      auditResourceLabel(
        { resource_kind: "channel", resource_id: 12, resource_name: "主力通道" } as never,
        t,
      ),
    ).toBe("主力通道");
  });

  it("keeps the localized resource ID for deleted or unnamed records", () => {
    expect(auditActorLabel({ actor_kind: "user", actor_id: 7 } as never, t)).toBe("团队成员");
    expect(auditResourceLabel({ resource_kind: "channel", resource_id: 12 } as never, t)).toBe(
      "通道 #12",
    );
  });
});
