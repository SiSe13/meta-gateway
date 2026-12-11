/**
 * 品牌改名（Meta-Gateway → Balbo）后的一次性存储键迁移。
 *
 * 旧版本把主题、语言、登录态等写在 `meta-gateway.*` 键下；新版本统一读 `balbo.*`。
 * 启动时把旧键复制到新键（新键已有值则不覆盖），再删除旧键，保证升级后用户偏好与登录状态不丢。
 * IndexedDB 库名不在此迁移范围内，consoleStore 仍沿用旧库名。
 */
const LEGACY_PREFIX = "meta-gateway.";
const NEXT_PREFIX = "balbo.";

function migrateStore(store: Storage) {
  const legacyKeys: string[] = [];
  for (let i = 0; i < store.length; i++) {
    const key = store.key(i);
    if (key && key.startsWith(LEGACY_PREFIX)) legacyKeys.push(key);
  }
  for (const key of legacyKeys) {
    const value = store.getItem(key);
    const nextKey = NEXT_PREFIX + key.slice(LEGACY_PREFIX.length);
    if (value !== null && store.getItem(nextKey) === null) store.setItem(nextKey, value);
    store.removeItem(key);
  }
}

export function migrateLegacyStorageKeys() {
  for (const getStore of [() => localStorage, () => sessionStorage]) {
    try {
      migrateStore(getStore());
    } catch {
      // 存储被禁用或配额不足时跳过，不影响启动。
    }
  }
}
