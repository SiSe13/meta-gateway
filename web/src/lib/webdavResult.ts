type Translate = (key: string, vars?: Record<string, string | number>) => string;

type WebDAVResultSummary = {
  status: string;
  direction?: string;
  category?: string;
  message?: string;
};

const messageKeys: Record<string, string> = {
  "backup is not a supported import document": "exchange.webdavResult.invalidBackup",
  "backup password required": "exchange.webdavResult.backupPasswordRequired",
  "backup holds no importable credentials": "exchange.webdavResult.emptyBackup",
  "backup unlock password required (not the webdav login password)":
    "exchange.webdavResult.backupPasswordRequired",
  "backup export failed": "exchange.webdavResult.exportFailed",
  "backup import failed": "exchange.webdavResult.importFailed",
  "backup serialize failed": "exchange.webdavResult.serializeFailed",
  "cannot verify remote file before upload": "exchange.webdavResult.verifyRemoteFailed",
  "decrypt failed": "exchange.webdavResult.decryptFailed",
  "direction must be download or upload": "exchange.webdavResult.invalidDirection",
  "encrypt backup failed": "exchange.webdavResult.encryptFailed",
  "export service unavailable": "exchange.webdavResult.serviceUnavailable",
  "import identity conflict": "exchange.webdavResult.identityConflict",
  "import service unavailable": "exchange.webdavResult.serviceUnavailable",
  "invalid request": "exchange.webdavResult.invalidRequest",
  "invalid webdav url": "exchange.webdavResult.invalidUrl",
  "no channels with credentials to back up": "exchange.webdavResult.noCredentials",
  "remote file is not a balbo exchange backup; upload skipped":
    "exchange.webdavResult.remoteBackupUnsupported",
  // 改名前版本返回的旧文案，滚动升级期间仍可能出现。
  "remote file is not a meta gateway exchange backup; upload skipped":
    "exchange.webdavResult.remoteBackupUnsupported",
  "scheduled webdav import disabled": "exchange.webdavResult.importDisabled",
  "scheduled webdav upload disabled": "exchange.webdavResult.uploadDisabled",
  "sync mode must be incremental or replace": "exchange.webdavResult.invalidSyncMode",
  "webdav authentication failed": "exchange.webdavResult.authenticationFailed",
  "webdav backup exceeds size limit": "exchange.webdavResult.backupTooLarge",
  "webdav backup file not found": "exchange.webdavResult.backupNotFound",
  "webdav backup imported (full replace)": "exchange.webdavResult.importedReplace",
  "webdav backup imported (incremental)": "exchange.webdavResult.importedIncremental",
  "webdav backup reachable": "exchange.webdavResult.backupReachable",
  "webdav backup uploaded": "exchange.webdavResult.backupUploaded",
  "webdav body read failed": "exchange.webdavResult.downloadFailed",
  "webdav connection test failed": "exchange.webdavResult.connectionTestFailed",
  "webdav download failed": "exchange.webdavResult.downloadFailed",
  "webdav download timed out": "exchange.webdavResult.downloadTimedOut",
  "webdav host blocked by outbound policy": "exchange.webdavResult.outboundBlocked",
  "webdav import disabled": "exchange.webdavResult.importDisabled",
  "webdav reachable": "exchange.webdavResult.reachable",
  "webdav request canceled or timed out": "exchange.webdavResult.requestTimedOut",
  "webdav upload disabled": "exchange.webdavResult.uploadDisabled",
  "webdav upload failed": "exchange.webdavResult.uploadFailed",
  "webdav url is invalid": "exchange.webdavResult.invalidUrl",
  "webdav url is required": "exchange.webdavResult.urlRequired",
  "webdav url must be http or https": "exchange.webdavResult.urlSchemeRequired",
  "another webdav sync is already running": "exchange.webdavResult.syncInProgress",
  "configure this direction's webdav url, username, and password in admin (or webdav_* env)":
    "exchange.webdavResult.notConfigured",
};

const externalImportMessageKeys: Record<string, string> = {
  "backup import failed": "exchange.webdavResult.externalImportFailed",
  "webdav backup exceeds size limit": "exchange.webdavResult.externalBackupTooLarge",
  "webdav backup file not found": "exchange.webdavResult.externalBackupNotFound",
  "webdav backup imported (full replace)": "exchange.webdavResult.externalImportedReplace",
  "webdav backup imported (incremental)": "exchange.webdavResult.externalImportedIncremental",
  "webdav body read failed": "exchange.webdavResult.externalDownloadFailed",
  "webdav download failed": "exchange.webdavResult.externalDownloadFailed",
  "webdav download timed out": "exchange.webdavResult.externalDownloadTimedOut",
};

const categoryKeys: Record<string, string> = {
  auth_failed: "exchange.webdavResult.authenticationFailed",
  body_too_large: "exchange.webdavResult.backupTooLarge",
  config_incomplete: "exchange.webdavResult.notConfigured",
  decrypt_failed: "exchange.webdavResult.decryptFailed",
  import_failed: "exchange.webdavResult.importFailed",
  internal_error: "exchange.webdavResult.serviceUnavailable",
  invalid_backup: "exchange.webdavResult.invalidBackup",
  not_found: "exchange.webdavResult.backupNotFound",
  outbound_blocked: "exchange.webdavResult.outboundBlocked",
  sync_in_progress: "exchange.webdavResult.syncInProgress",
  upstream_failure: "exchange.webdavResult.connectionFailed",
  validation_error: "exchange.webdavResult.invalidConfiguration",
};

/** 将 WebDAV 后端返回的结果说明转换为当前界面的语言。 */
export function formatWebDAVResultMessage(result: WebDAVResultSummary, t: Translate): string {
  const message = result.message?.trim();
  if (message) {
    const normalizedMessage = message.toLowerCase();
    const externalImportMessageKey =
      result.direction === "download" ? externalImportMessageKeys[normalizedMessage] : undefined;
    if (externalImportMessageKey) return t(externalImportMessageKey);
    const messageKey = messageKeys[normalizedMessage];
    if (messageKey) return t(messageKey);

    const httpStatus = /^webdav connection test failed \(http (\d{3})\)$/i.exec(message);
    if (httpStatus) {
      return t("exchange.webdavResult.connectionTestHttpFailed", {
        code: httpStatus[1] ?? "",
      });
    }

    if (normalizedMessage.startsWith("cannot verify remote file before upload:")) {
      return t("exchange.webdavResult.verifyRemoteFailed");
    }
  }

  const categoryKey = result.category ? categoryKeys[result.category] : undefined;
  if (categoryKey) return t(categoryKey);

  switch (result.status) {
    case "success":
      return t("exchange.webdavResult.success");
    case "skipped":
      return t("exchange.webdavResult.skipped");
    default:
      return t("exchange.webdavResult.failed");
  }
}
