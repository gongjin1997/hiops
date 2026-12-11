// 数据格式（DESIGN.md 4.7）：时间、相对时间、时长、数量、百分比、字节、ID 与哈希、空值。
import dayjs from "dayjs";
import { msg } from "@/i18n";

export const EMPTY = msg.common.empty;

type TimeInput = string | number | Date | null | undefined;

const toDayjs = (v: TimeInput) => {
  if (v === null || v === undefined || v === "" || v === 0) return null;
  const d = typeof v === "number" && v < 1e12 ? dayjs.unix(v) : dayjs(v);
  return d.isValid() && d.year() > 1970 ? d : null;
};

/** 完整时间：2026-12-02 14:32:08（24 小时制，浏览器本地时区）。 */
export function formatTime(v: TimeInput): string {
  const d = toDayjs(v);
  return d ? d.format("YYYY-MM-DD HH:mm:ss") : EMPTY;
}

/** 日期：2026-12-02。 */
export function formatDate(v: TimeInput): string {
  const d = toDayjs(v);
  return d ? d.format("YYYY-MM-DD") : EMPTY;
}

/** 相对时间，只用在“最近”类列表里；悬停显示完整时间（由 Time 组件负责）。 */
export function formatRelative(v: TimeInput, now: Date = new Date()): string {
  const d = toDayjs(v);
  if (!d) return EMPTY;
  const n = dayjs(now);
  const diffMin = n.diff(d, "minute");
  if (diffMin < 1 && n.diff(d, "second") >= -60) return msg.common.justNow;
  if (diffMin >= 1 && diffMin < 60) return msg.common.minutesAgo(diffMin);
  if (d.isSame(n, "day")) return msg.common.todayAt(d.format("HH:mm"));
  if (d.isSame(n.subtract(1, "day"), "day")) return msg.common.yesterdayAt(d.format("HH:mm"));
  return d.format("YYYY-MM-DD HH:mm:ss");
}

/** 时长：中文单位，最多两级。“41 秒”“2 分 37 秒”“1 小时 5 分”。输入单位是秒。 */
export function formatDuration(seconds: number | null | undefined): string {
  if (seconds === null || seconds === undefined || !Number.isFinite(seconds) || seconds < 0) return EMPTY;
  const s = Math.round(seconds);
  const D = msg.common.duration;
  if (s < 60) return D.s(s);
  const m = Math.floor(s / 60);
  if (m < 60) return s % 60 ? D.ms(m, s % 60) : D.m(m);
  const h = Math.floor(m / 60);
  if (h < 24) return m % 60 ? D.hm(h, m % 60) : D.h(h);
  const d = Math.floor(h / 24);
  return h % 24 ? D.dh(d, h % 24) : D.d(d);
}

/** 两个时间点之间的时长（秒）；结束时间为空时算到现在。 */
export function secondsBetween(start: TimeInput, end?: TimeInput): number | null {
  const a = toDayjs(start);
  if (!a) return null;
  const b = toDayjs(end) ?? dayjs();
  return Math.max(0, b.diff(a, "second"));
}

const intFmt = new Intl.NumberFormat("en-US", { maximumFractionDigits: 0 });
const decFmt = new Intl.NumberFormat("en-US", { maximumFractionDigits: 2 });

/** 数量：千分位。 */
export function formatNumber(v: number | null | undefined, digits?: number): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return EMPTY;
  if (digits !== undefined) return new Intl.NumberFormat("en-US", { maximumFractionDigits: digits }).format(v);
  return Number.isInteger(v) ? intFmt.format(v) : decFmt.format(v);
}

/** 百分比，最多一位小数。输入 0–1 的比例，或用 isRatio=false 传 0–100。 */
export function formatPercent(v: number | null | undefined, isRatio = true): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return EMPTY;
  const p = isRatio ? v * 100 : v;
  return `${Math.round(p * 10) / 10}%`;
}

const UNITS = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];
/** 字节：二进制单位，一位小数。 */
export function formatBytes(v: number | null | undefined): string {
  if (v === null || v === undefined || !Number.isFinite(v) || v < 0) return EMPTY;
  if (v < 1024) return `${v} B`;
  let n = v;
  let i = 0;
  while (n >= 1024 && i < UNITS.length - 1) {
    n /= 1024;
    i += 1;
  }
  return `${n.toFixed(1)} ${UNITS[i]}`;
}

/** ID、哈希过长时中间省略：sha256:9f2c…e41b。 */
export function middleEllipsis(v: string, head = 12, tail = 4): string {
  if (!v) return EMPTY;
  if (v.length <= head + tail + 1) return v;
  return `${v.slice(0, head)}…${v.slice(-tail)}`;
}

/** 空值统一显示一字线。 */
export function orEmpty(v: unknown): string {
  if (v === null || v === undefined) return EMPTY;
  const s = String(v).trim();
  return s ? s : EMPTY;
}

/** 是否：“是”“否”。 */
export const formatBool = (v: boolean | null | undefined): string => (v === null || v === undefined ? EMPTY : v ? msg.common.yes : msg.common.no);

/** 人：姓名后跟登录名（需要区分时）。 */
export function formatPerson(name?: string | null, username?: string | null): string {
  const n = (name ?? "").trim();
  const u = (username ?? "").trim();
  if (n && u && n !== u) return `${n} ${u}`;
  return n || u || EMPTY;
}
