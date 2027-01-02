import assert from "node:assert/strict";
import {
  CUSTOM_LISTEN_PRESET,
  formatListenCandidateLabel,
  listenPresetOptions,
  matchListenPreset,
  normalizeListenAddresses,
} from "../modules/inbound-listen-model.js";

export async function run() {
  // Server-resolved listen_addresses are preserved and deduplicated, ignoring wildcards/loopback.
  const fromServer = normalizeListenAddresses([
    { address: "0.0.0.0", family: "ipv4", source: "interface", interface: "eth0" },
    { address: "127.0.0.1", family: "ipv4", source: "interface", interface: "lo" },
    { address: "198.35.26.96", family: "ipv4", source: "interface", interface: "eth0", public_address: "198.35.26.96" },
    { address: "198.35.26.96", family: "ipv4", source: "interface", interface: "eth0" },
    { address: "10.0.0.5", family: "ipv4", source: "interface", interface: "ens3", public_address: "93.184.216.34" },
    { address: "[2001:4860:4860::8888]", family: "ipv6", source: "interface", interface: "eth0" },
  ]);
  assert.equal(fromServer.length, 3);
  assert.equal(formatListenCandidateLabel(fromServer[0]), "198.35.26.96 (eth0)");
  assert.equal(formatListenCandidateLabel(fromServer[1]), "10.0.0.5 (ens3 · 公网 93.184.216.34)");
  assert.equal(formatListenCandidateLabel(fromServer[2]), "2001:4860:4860::8888 (eth0)");

  // Fallback to older workspace payloads without listen_addresses.
  const fallback = normalizeListenAddresses(undefined, {
    metrics: {
      network_interfaces: [{ name: "eth0", addresses: ["10.1.0.2", "fe80::1%eth0"] }],
      public_ip_bindings: [{ address: "93.184.216.34", local_address: "10.1.0.2" }],
    },
  });
  assert.deepEqual(fallback, [{ address: "10.1.0.2", family: "ipv4", source: "interface", interface: "eth0", public_address: "93.184.216.34" }]);

  // Empty array from server (e.g. caller lacks metrics.read) must not fall back to agent fields.
  assert.deepEqual(normalizeListenAddresses([], { node_ips: [{ address: "93.184.216.34", source: "probe" }] }), []);

  // Default wildcard ordering matches protocol default (0.0.0.0 vs ::) with concise labels.
  const v4Options = listenPresetOptions(fromServer, "0.0.0.0");
  assert.deepEqual(v4Options[0], ["0.0.0.0", "0.0.0.0"]);
  assert.deepEqual(v4Options[1], ["::", "::"]);
  assert.equal(v4Options[2][0], "198.35.26.96");
  assert.deepEqual(v4Options.at(-1), [CUSTOM_LISTEN_PRESET, "自定义"]);

  const v6DefaultOptions = listenPresetOptions(fromServer, "::");
  assert.deepEqual(v6DefaultOptions[0], ["::", "::"]);
  assert.deepEqual(v6DefaultOptions[1], ["0.0.0.0", "0.0.0.0"]);

  assert.equal(matchListenPreset("0.0.0.0", v4Options), "0.0.0.0");
  assert.equal(matchListenPreset("10.0.0.5", v4Options), "10.0.0.5");
  assert.equal(matchListenPreset("127.0.0.1", v4Options), CUSTOM_LISTEN_PRESET);
  assert.equal(matchListenPreset("localhost", v4Options), CUSTOM_LISTEN_PRESET);
}
