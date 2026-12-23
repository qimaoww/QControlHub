import { panelDefaults, panelSettingOptions } from "../modules/runtime-defaults.js";
// Appearance belongs to this runtime and is reset with its authenticated session.
let preferences = {}, timeZone;
let relativeFormatter;
const formatters = new Map();
const dateFields = { year: "numeric", month: "numeric", day: "numeric" };
const clockFields = { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false };

export function panelTimeZone() {
  return timeZone;
}

export function applyAppearance(settings = {}) {
  if (settings.time_zone !== preferences.time_zone) {
    formatters.clear();
    try {
      const zone = settings.time_zone;
      timeZone = zone && zone !== "browser" ? new Intl.DateTimeFormat("zh-CN", { timeZone: zone }).resolvedOptions().timeZone : undefined;
    } catch {
      timeZone = undefined;
    }
  }
  preferences = settings;
  const scale = panelSettingOptions.ui_font_scale.includes(Number(settings.ui_font_scale)) ? Number(settings.ui_font_scale) : panelDefaults.ui_font_scale;
  document.documentElement.dataset.fontScale = String(scale);
}

let browserOffset;
function absoluteDate(timestamp, style, fields) {
  const timeZone = panelTimeZone();
  if (!timeZone) {
    // Rebuild cached browser formatters if the environment changes offset.
    const offset = new Date(timestamp).getTimezoneOffset();
    if (offset !== browserOffset) {
      formatters.clear();
      browserOffset = offset;
    }
  }
  let formatter = formatters.get(style);
  if (!formatter) {
    formatter = new Intl.DateTimeFormat('zh-CN', { ...fields, timeZone });
    formatters.set(style, formatter);
  }
  return formatter.format(timestamp);
}

export function compactDate(value, { includeDate = true } = {}) {
  const timestamp = new Date(value).getTime();
  if (value == null || !Number.isFinite(timestamp)) return '时间未知';
  const fields = { hour: '2-digit', minute: '2-digit', hour12: false };
  if (includeDate) Object.assign(fields, { month: '2-digit', day: '2-digit' });
  return absoluteDate(timestamp, includeDate ? 'compact-date' : 'compact-time', fields);
}

export function panelClockTime(value) {
  const timestamp = new Date(value).getTime();
  return value != null && Number.isFinite(timestamp) ? absoluteDate(timestamp, 'clock', clockFields) : "—";
}

export function panelCalendarDate(value) {
  const timestamp = new Date(value).getTime();
  return value && Number.isFinite(timestamp) ? absoluteDate(timestamp, 'calendar-date', dateFields) : "—";
}

export function savedAt(value) {
  const formatted = formatDate(value);
  return formatted === "—" ? "未知" : formatted;
}

// Polling keeps the time reference of each unchanged record. Store only keys
// in the current result so removed records cannot accumulate across reads.
export function captureReadTimes() {
  let previous = new Map();
  return keys => {
    const now = Date.now();
    previous = new Map(keys.map(key => [key, previous.get(key) ?? now]));
    return previous;
  };
}

export function formatDate(value, { now = Date.now(), relative = true } = {}) {
  const timestamp = new Date(value).getTime();
  if (!value || !Number.isFinite(timestamp) || timestamp <= 0) return "—";
  const absolute = absoluteDate(timestamp, 'full', { ...dateFields, ...clockFields });
  if (!relative || preferences.time_display !== "absolute-relative") return absolute;
  const elapsed = (timestamp - now) / 1000;
  const [seconds, unit] = Math.abs(elapsed) < 60 ? [1, "second"] : Math.abs(elapsed) < 3600 ? [60, "minute"] : Math.abs(elapsed) < 86400 ? [3600, "hour"] : [86400, "day"];
  relativeFormatter ||= new Intl.RelativeTimeFormat("zh-CN", { numeric: "auto" });
  return `${absolute} · ${relativeFormatter.format(Math.round(elapsed / seconds), unit)}`;
}
