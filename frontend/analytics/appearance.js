import { panelDefaults, panelSettingOptions } from "../modules/runtime-defaults.js";
// Appearance belongs to this runtime and is reset with its authenticated session.
let preferences = {};
let dateFormatter, datePreference, dateBrowserZone, dateOffset, relativeFormatter;
const dateFields = { year: "numeric", month: "numeric", day: "numeric", hour: "numeric", minute: "numeric", second: "numeric", hour12: false };
export function applyAppearance(settings = {}) {
  preferences = settings;
  dateFormatter = relativeFormatter = undefined;
  const scale = panelSettingOptions.ui_font_scale.includes(Number(settings.ui_font_scale)) ? Number(settings.ui_font_scale) : panelDefaults.ui_font_scale;
  document.documentElement.style.fontSize = `${scale}%`;
}
const compactFormatters = new Map();
let compactZone;
export function compactDate(value, { includeDate = true } = {}) {
  const timestamp = Date.parse(value);
  if (!Number.isFinite(timestamp)) return '时间未知';
  const zone = preferences.time_zone && preferences.time_zone !== 'browser' ? preferences.time_zone : undefined;
  if (compactZone !== zone) {
    compactZone = zone;
    compactFormatters.clear();
  }
  let formatter = compactFormatters.get(includeDate);
  if (!formatter) {
    const fields = { hour:'2-digit', minute:'2-digit', hour12:false };
    if (includeDate) Object.assign(fields, { month:'2-digit', day:'2-digit' });
    try { formatter = new Intl.DateTimeFormat('zh-CN', {...fields, timeZone:zone}); }
    catch { formatter = new Intl.DateTimeFormat('zh-CN', fields); }
    compactFormatters.set(includeDate, formatter);
  }
  return formatter.format(timestamp);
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

export function formatDate(value, { now = Date.now() } = {}) {
  const timestamp = new Date(value).getTime();
  if (!value || !Number.isFinite(timestamp) || timestamp <= 0) return "—";
  const timeZone = preferences.time_zone && preferences.time_zone !== "browser" ? preferences.time_zone : undefined;
  // Keep one formatter for the active preference. The native offset detects
  // browser time-zone changes without constructing another Intl formatter on
  // every row; the display contains no zone name, so equal offsets are equal.
  const offset = new Date(timestamp).getTimezoneOffset();
  if (!dateFormatter || datePreference !== timeZone || dateBrowserZone && dateOffset !== offset) {
    dateBrowserZone = !timeZone;
    try { dateFormatter = new Intl.DateTimeFormat("zh-CN", { ...dateFields, timeZone }); }
    catch { dateFormatter = new Intl.DateTimeFormat("zh-CN", dateFields); dateBrowserZone = true; }
    datePreference = timeZone; dateOffset = offset;
  }
  const absolute = dateFormatter.format(timestamp);
  if (preferences.time_display !== "absolute-relative") return absolute;
  const elapsed = (timestamp - now) / 1000;
  const [seconds, unit] = Math.abs(elapsed) < 60 ? [1, "second"] : Math.abs(elapsed) < 3600 ? [60, "minute"] : Math.abs(elapsed) < 86400 ? [3600, "hour"] : [86400, "day"];
  relativeFormatter ||= new Intl.RelativeTimeFormat("zh-CN", { numeric: "auto" });
  return `${absolute} · ${relativeFormatter.format(Math.round(elapsed / seconds), unit)}`;
}
