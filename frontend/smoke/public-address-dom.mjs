import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { clientAccessExport } from "../modules/client-access-model.js";
export async function run() {
// Each address row is the copy control. The browser suite exercises every
// stack in both views, including masking and keyboard activation.
{
  const css = readFileSync(new URL("../analytics/theme.css", import.meta.url), "utf8");
  const nodes = readFileSync(new URL("../analytics/nodes.js", import.meta.url), "utf8");
  assert.match(nodes, /primary\.map\(row => addressButton\(row\)\)/);
  assert.match(nodes, /'data-ip-family':row.cls,'data-refresh-key':row.cls/);
  assert.match(nodes, /node\('button',\{type:'button',className:'nm-endpoint-value'/);
  assert.match(nodes, /title:`\$\{visible\} · 点击复制`/);
  assert.doesNotMatch(nodes, /selectedFamily|className:'nm-family'|nm-copy/);
  assert.match(nodes, /copyText\(row.value,ctx.current\)/);
  assert.match(css, /--mono: ui-monospace, "SFMono-Regular", "Cascadia Mono", "Consolas", monospace, "PingFang SC", "Microsoft YaHei", sans-serif;/);
  const globeEndpointFont = /^\.a-lm-name\.is-ext \{[^{}]+\}$/m;
  assert.doesNotMatch(css.replace(globeEndpointFont, ""), /(?:,|\s)monospace\s*[);}]/);
  assert.match(css, /\.nm-endpoint \{[^}]*flex-direction:column[^}]*gap:4px[^}]*min-height:42px/);
  assert.match(css, /\.nm-ip-label \{[^}]*34px[^}]*#64748b[^}]*11\.5px[^}]*var\(--font-ui\)/);
  assert.match(css, /\.nm-ip-value \{[^}]*text-overflow:ellipsis[^}]*white-space:nowrap[^}]*#0f172a[^}]*12\.5px[^}]*var\(--font-ui\)/);
  assert.match(css, /\[data-ip-family=v6\] \.nm-ip-value \{[^}]*#334155[^}]*12px/);
  assert.doesNotMatch(css, /\.nm-copy\b/);
}

// Native exports consume server-produced URIs. IPv6 brackets, hostname/IPv4
// ports and secrets must survive the actual shared export model unchanged.
for (const address of ["[2606:4700:4700::1111]:443", "[::1]:443", "93.184.216.34:443", "node.example.com:8443"]) {
  const uri = `trojan://secret@${address}`;
  assert.equal(clientAccessExport({profile:{format:"URI",uri}}, "url").value, uri);
}
assert.equal(clientAccessExport({profile:{uri:""}}, "url").value, "");

// Live address updates, source labels, copy targets and relay filtering run
// on the native page and details in browser/agent-overview.mjs.
}
