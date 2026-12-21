const byteFormatters = [0, 1].map(maximumFractionDigits => new Intl.NumberFormat("zh-CN", { maximumFractionDigits }));
export const bytes = value => {
  const amount = Math.max(0, Number(value) || 0);
  const exponent = amount ? Math.max(0, Math.min(4, Math.floor(Math.log(amount) / Math.log(1024)))) : 0;
  return `${byteFormatters[exponent ? 1 : 0].format(amount / 1024 ** exponent)}\u00a0${["B", "KB", "MB", "GB", "TB"][exponent]}`;
};
export const trafficDayColumns = ['日期（UTC）', '接收', '发送', '合计', '接收采样峰值', '发送采样峰值'];

export function trafficDayRows(days, formatBytes = bytes) {
  return days.flatMap(day => {
    const sampled = day.peak_sampled || day.peak_receive_bps > 0 || day.peak_send_bps > 0;
    const peak = value => sampled ? `${formatBytes(value)}/s` : '—';
    const rows = [[day.day, formatBytes(day.received_bytes), formatBytes(day.sent_bytes), formatBytes(day.used_bytes), peak(day.peak_receive_bps), peak(day.peak_send_bps)]];
    if (day.undated_since) {
      const rx = day.undated_received_bytes || 0, tx = day.undated_sent_bytes || 0;
      const start = day.undated_since === '0001-01-01' ? '起始未知' : day.undated_since;
      rows.push([`${start} 至 ${day.day}（日期待定）`, formatBytes(rx), formatBytes(tx), formatBytes(rx + tx), '—', '—']);
    }
    return rows;
  });
}
