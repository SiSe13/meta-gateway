import { describe, expect, it } from "vitest";

import { translate } from "../i18n";
import { formatWebDAVResultMessage } from "./webdavResult";

describe("formatWebDAVResultMessage", () => {
  const zh = (key: string, vars?: Record<string, string | number>) => translate("zh-CN", key, vars);

  it("translates known import outcomes", () => {
    expect(
      formatWebDAVResultMessage(
        {
          status: "success",
          direction: "backup_import",
          message: "webdav backup imported (incremental)",
        },
        zh,
      ),
    ).toBe("云端备份已增量导入。");
  });

  it("labels AAH platform migration separately from native cloud backup restore", () => {
    expect(
      formatWebDAVResultMessage(
        {
          status: "success",
          direction: "download",
          message: "webdav backup imported (incremental)",
        },
        zh,
      ),
    ).toBe("外部平台备份已增量导入。");
  });

  it("names the missing AAH file instead of calling it a cloud backup", () => {
    expect(
      formatWebDAVResultMessage(
        {
          status: "failed",
          direction: "download",
          message: "webdav backup file not found",
        },
        zh,
      ),
    ).toBe("未找到 AAH 备份文件，请检查 WebDAV 地址和备份路径。");
  });

  it("keeps HTTP status details while translating connection failures", () => {
    expect(
      formatWebDAVResultMessage(
        { status: "failed", message: "webdav connection test failed (HTTP 401)" },
        zh,
      ),
    ).toBe("连接测试失败，服务器返回 HTTP 401。");
  });

  it("uses a localized category when the backend message is unknown", () => {
    expect(
      formatWebDAVResultMessage(
        { status: "failed", category: "auth_failed", message: "new backend wording" },
        zh,
      ),
    ).toBe("网盘账号或密码认证失败，请检查 WebDAV 登录凭据。");
  });

  it("never exposes an unknown backend message", () => {
    expect(
      formatWebDAVResultMessage({ status: "failed", message: "unexpected backend error" }, zh),
    ).toBe("操作失败，请检查配置后重试。");
  });
});
