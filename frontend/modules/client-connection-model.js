import { geoRegionDetails } from "./region-model.js";

import { wallTime, wallTimeInstant } from "./wall-time.js";

export function defaultConnectionFilters(now = Date.now(), timeZone) {
  return { period: "day", date: wallTime(now, timeZone).slice(0, 10), include_non_public: "" };
}

export function connectionQuery(filters, cursor = "", nodeOrder = [], timeZone) {
  // This page has no timeline chart. Avoid a second distinct aggregate over
  // the same history range while preserving the API default for other callers.
  const params = new URLSearchParams({ group_by: "ip", timeline: "false" });
  for (const key of ["agent_id", "engine", "client_ip", "country_code", "include_non_public"]) {
    if (filters[key]) params.set(key, filters[key]);
  }
  let since, until;
  if (filters.date !== undefined) {
    const date = new Date(`${filters.date}T00:00:00Z`);
    if (!/^\d{4}-\d{2}-\d{2}$/.test(filters.date) ||
        !Number.isFinite(+date) || date.toISOString().slice(0, 10) !== filters.date)
      throw new Error("请选择有效的查询日期");
    // Step the calendar, not the elapsed time. A browser-local day can
    // be 23 or 25 hours where daylight saving time changes.
    const monthly = filters.period === "month";
    if (monthly) date.setUTCDate(1);
    const midnight = () => {
      const local = date.toISOString().slice(0, 16);
      return timeZone ? wallTimeInstant(local, timeZone) : new Date(local);
    };
    since = midnight();
    if (monthly) {
      date.setUTCMonth(date.getUTCMonth() + 1);
      params.set("bucket", "day");
    } else {
      date.setUTCDate(date.getUTCDate() + 1);
    }
    until = midnight();
  } else {
    since = new Date(filters.since);
    until = new Date(filters.until);
  }
  if (!Number.isFinite(+since) || !Number.isFinite(+until) || until <= since || until - since > 32 * 86400000)
    throw new Error("请选择有效的时间范围，单次最多查询 32 天");
  params.set("since", since.toISOString());
  params.set("until", until.toISOString());
  if (cursor) params.set("cursor", cursor);
  for (const id of nodeOrder) params.append("node_order", id);
  return params;
}

export function connectionSourceLabel(source) {
  if (!source.updated_at) return "等待内核日志";
  return { ok: "已读取内核日志", partial: "日志不完整", unavailable: "日志不可用" }[source.status] || "等待内核日志";
}

export function connectionSourceDetail(source) {
  if (!source.updated_at) return "面板尚无可读取的内核日志，请检查内核日志是否开启。";
  return "来源 IP 已从内核日志提取入库，可按日期查询历史记录。";
}

export function connectionLocationLabel(location) {
  if (location?.non_public) return "非公网";
  const region = geoRegionDetails(location?.country_code);
  if (!region) return "—";
  return region.code === "CN" && location.province ? `${region.name} · ${location.province}` : region.name;
}
