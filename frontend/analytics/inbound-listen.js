import { CUSTOM_LISTEN_PRESET, listenPresetOptions, matchListenPreset, normalizeListenAddresses } from "../modules/inbound-listen-model.js";
import { node } from "./ui.js";

// Bind a compact Agent-IP / wildcard quick selector inside an existing listen
// address field while keeping input[name="listen"] directly editable.
export function bindInboundListenField(input, { listenAddresses, agent, defaultListen = "0.0.0.0" } = {}) {
  const container = input?.closest(".a-field");
  if (!input || !container) return { sync() {}, setCandidates() {} };
  let candidates = normalizeListenAddresses(listenAddresses, agent);
  let options = listenPresetOptions(candidates, defaultListen);
  const select = node("select", {
    className: "a-listen-select",
    "data-listen-preset": "",
    "aria-label": "快速复用监听地址",
  });
  function rebuildOptions() {
    select.replaceChildren(...options.map(([value, label]) => node("option", { value }, label)));
  }
  function sync() {
    const locked = Boolean(input.readOnly || input.disabled);
    select.hidden = locked;
    select.disabled = locked;
    if (!locked) select.value = matchListenPreset(input.value, options);
  }
  rebuildOptions();
  container.append(select);
  sync();
  select.addEventListener("change", () => {
    if (input.readOnly || input.disabled) return;
    if (select.value === CUSTOM_LISTEN_PRESET) {
      input.focus();
      input.select?.();
      return;
    }
    if (input.value !== select.value) {
      input.value = select.value;
      input.dispatchEvent(new Event("input", { bubbles: true }));
    }
  });
  input.addEventListener("input", sync);
  input.addEventListener("change", sync);
  return {
    sync,
    setCandidates(nextAddresses, nextAgent, nextDefault = defaultListen) {
      defaultListen = nextDefault;
      candidates = normalizeListenAddresses(nextAddresses, nextAgent);
      options = listenPresetOptions(candidates, defaultListen);
      rebuildOptions();
      sync();
    },
    hasAgentIP(value) {
      const trimmed = String(value || "").trim();
      return candidates.some(item => item.address === trimmed);
    },
  };
}
