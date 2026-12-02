# WebDAV 云备份

配置 WebDAV 地址和凭据，为当前网关保存一份云端备份。定时任务只会导出并上传；恢复时由管理员手动点击“导入云端备份”，从同一个文件增量合并或全量覆盖。

All API Hub（AAH）等其他平台的备份属于数据迁移，与 Meta Gateway 云备份恢复是不同功能。AAH 网盘地址、账号和密码在独立的“从 AAH 网盘导入”区域配置；手动导入时按 AAH 默认路径读取。两项功能使用各自的 WebDAV 连接，本地 JSON 文件仍可从“从文件导入”区域导入。

## 环境变量

| 变量 | 作用 | 默认 |
| :--- | :--- | :--- |
| `WEBDAV_UPLOAD_ENABLED` | 是否启用定时导出 | `false` |
| `WEBDAV_UPLOAD_URL` / `WEBDAV_UPLOAD_USERNAME` / `WEBDAV_UPLOAD_PASSWORD` | 云备份 WebDAV 连接；未设置时沿用对应的 `WEBDAV_*` 变量 | 空 |
| `WEBDAV_UPLOAD_BACKUP_PASSWORD` | 云备份加密与解锁密码 | 空 |
| `WEBDAV_CRON` | 定时导出频率 | `0 */6 * * *` |
| `WEBDAV_URL` / `WEBDAV_USERNAME` / `WEBDAV_PASSWORD` | AAH 迁移专用 WebDAV 连接 | 空 |
| `WEBDAV_BACKUP_PASSWORD` | AAH 加密备份的解锁密码 | 空 |
| `WEBDAV_SYNC_ENABLED` | 旧版 AAH 定时导入开关，仅保留兼容 | `false` |
| `WEBDAV_MAX_BYTES` | 下载文件大小上限 | — |

管理界面分别保存 AAH 迁移与云备份的连接凭据。AAH 导入仅在手动点击时运行，不会按计划自动拉取。

## 管理接口

| 接口 | 作用 |
| :--- | :--- |
| `GET` / `PUT /admin/webdav/settings` | 读写 WebDAV 连接和定时导出计划 |
| `GET /admin/webdav/status` | 最近一次备份或手动恢复结果 |
| `POST /admin/webdav/test` | 测试网盘连接（不导入、不上传） |
| `POST /admin/webdav/sync` | `upload` 立即备份；`backup_import` 手动恢复 Meta Gateway 云备份；`download` 手动导入 AAH 备份 |

Meta Gateway 云备份目录默认使用 `meta-gateway-backup/meta-gateway-1-0.json`，首次备份会自动创建缺失目录和文件；手动云端恢复读取同一文件。AAH 网盘导入按 `all-api-hub-backup/all-api-hub-1-0.json` 查找自动备份。若 WebDAV 地址填写为具体 `.json` 文件，则按该地址读取。

结果状态有三种：`success`、`failed`、`skipped`。`skipped` 是「这一轮没有可同步的东西」，不是失败。

## 加密封套

云备份使用与 All-API-Hub 兼容的加密封套：

| 项 | 值 |
| :--- | :--- |
| 密钥派生 | PBKDF2-SHA256 / 250000 轮 |
| 加密 | AES-256-GCM |
| 编码 | base64 的 salt / iv / ct |
| type | `all-api-hub-webdav-backup-encrypted` |

这只说明加密封套兼容。定时任务仍只负责上传 Meta Gateway 云备份，不会自动导入；AAH 网盘导入需要在“导入其他平台数据”中手动点击。

## 相关

- [备份与恢复](./backup-restore)
- [数据保留策略](./retention)
- [参考 / 环境变量](/reference/env-vars)
