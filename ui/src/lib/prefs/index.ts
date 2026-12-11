// 本地偏好（DESIGN.md 2.8 第 6 条）：localStorage 只存纯界面偏好——侧栏折叠、表格列设置、密度、上次用的视图；
// 决定“显示哪份数据”的状态（环境、筛选、页码）不放这里，放在地址里。
const PREFIX = "hiops.pref.";

export function readPref<T>(key: string, fallback: T): T {
  try {
    const raw = window.localStorage.getItem(PREFIX + key);
    return raw === null ? fallback : (JSON.parse(raw) as T);
  } catch {
    return fallback;
  }
}

export function writePref<T>(key: string, value: T): void {
  try {
    window.localStorage.setItem(PREFIX + key, JSON.stringify(value));
  } catch {
    /* 存储不可用时忽略：偏好丢了不影响功能 */
  }
}

export function clearPref(key: string): void {
  try {
    window.localStorage.removeItem(PREFIX + key);
  } catch {
    /* 同上 */
  }
}
