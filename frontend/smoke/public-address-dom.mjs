import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { clientAccessExport } from "../modules/client-access-model.js";
export async function run() {
// The selected protocol owns both the visible text and its copy action. Long
// IPv6 keeps its suffix on desktop and wraps inside the expanded mobile row.
{
  const css = readFileSync(new URL("../analytics/theme.css", import.meta.url), "utf8");
  const nodes = readFileSync(new URL("../analytics/nodes.js", import.meta.url), "utf8");
  assert.match(nodes, /node\('span',\{'data-family':item.cls,'data-selected':''\},item.label\)/);
  assert.match(nodes, /button\(item.label,[\s\S]*?selectedFamily\.set\(agent.id, item.cls\)/);
  assert.match(nodes, /copyText\(row.value,ctx.current\)/);
  assert.match(css, /\.nm-family :is\(span,\.a-button\) \{[^}]*font:[^}]*var\(--font-ui\)/);
  assert.match(css, /\.nm-endpoint-value \.nm-ip-value \{[^}]*font:[^}]*var\(--font-ui\)/);
  assert.match(css, /\.nm-ip-prefix \{[^}]*text-overflow:ellipsis/);
  assert.match(css, /\.nm-ip-suffix \{[^}]*flex:none/);
  assert.match(css, /\.nm-endpoint-value \.nm-copy \{[^}]*flex:0 0 24px/);
  assert.match(css, /\.nm-mobile-ip \.nm-copy \{[^}]*min-height:44px/);
  assert.match(css, /\.nm-mobile-ip \.nm-ip-value \{[^}]*overflow-wrap:anywhere/);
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
