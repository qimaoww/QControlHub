// Calendar fields for a particular zone; these are not UTC dates or instants.
const formatters = new Map();

export function wallTime(value, timeZone) {
  const date = new Date(value);
  if (value == null || !Number.isFinite(+date)) return "";
  const zone = timeZone || Intl.DateTimeFormat().resolvedOptions().timeZone;
  let formatter = formatters.get(zone);
  if (!formatter) {
    formatter = new Intl.DateTimeFormat("en-CA", {
      timeZone: zone, year: "numeric", month: "2-digit", day: "2-digit",
      hour: "2-digit", minute: "2-digit", hourCycle: "h23",
    });
    formatters.set(zone, formatter);
  }
  const fields = Object.fromEntries(formatter.formatToParts(date).map(part => [part.type, part.value]));
  return `${fields.year.padStart(4, "0")}-${fields.month}-${fields.day}T${fields.hour}:${fields.minute}`;
}

export function wallTimeInstant(value, timeZone) {
  const naive = new Date(`${value}Z`);
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value) ||
      !Number.isFinite(+naive) || naive.toISOString().slice(0, 16) !== value) return new Date(NaN);
  if (!timeZone) {
    const local = new Date(value);
    return wallTime(local) === value ? local : new Date(NaN);
  }
  // Try the offsets on both sides of a potential clock change. A repeated
  // time uses the earlier instant; a nonexistent time cannot be submitted.
  const day = 86400000;
  const candidates = [-day, day].map(offset => {
    const probe = +naive + offset;
    const difference = Date.parse(`${wallTime(probe, timeZone)}Z`) - probe;
    return new Date(+naive - difference);
  }).filter(candidate => wallTime(candidate, timeZone) === value);
  return new Date(candidates.length ? Math.min(...candidates) : NaN);
}
