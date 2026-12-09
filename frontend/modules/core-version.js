// Mirrors core.FormatCoreVersion for banners reported by older Agents.
export function formatCoreVersion(version, engine) {
  const words = typeof version === "string" ? version.match(/[^\p{White_Space}]+/gu) ?? [] : [];
  for (let i = 0; i < words.length; i++) {
    const prefix = words[i].toLowerCase();
    if (prefix === "version" || prefix === engine) {
      if (engine === "mihomo" && prefix === engine && words[i + 1]?.toLowerCase() === "meta") i++;
      continue;
    }
    if (engine === "mihomo" && (prefix === "clash" || prefix === "clash.meta") ||
        engine === "ss-rust" && (prefix === "shadowsocks" || prefix === "shadowsocks-rust")) continue;
    if (prefix === "unknown") return "";
    if (/^[0-9]/.test(words[i])) return "v" + words[i];
    if (/^V[0-9]/.test(words[i])) return "v" + words[i].slice(1);
    return words[i];
  }
  return "";
}
