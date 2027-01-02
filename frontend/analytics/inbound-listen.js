import { CUSTOM_LISTEN_PRESET, listenPresetOptions, matchListenPreset, normalizeListenAddresses } from "../modules/inbound-listen-model.js";
import { node, setSelectOptions } from "./ui.js";

// Present the listen address as a single dropdown (0.0.0.0, ::, readable Agent
// IPs, or custom) and reveal input[name="listen"] only when "自定义" is active
// or when the field is locked read-only/disabled.
export function bindInboundListenField(input, { listenAddresses, agent, defaultListen = "0.0.0.0" } = {}) {
  const container = input?.closest(".a-field");
  if (!input || !container) return { sync() {}, setCandidates() {}, hasAgentIP() { return false; } };
  const label = container.querySelector("label.a-field-label");
  const inputID = input.id;
  let candidates = normalizeListenAddresses(listenAddresses, agent);
  let options = listenPresetOptions(candidates, defaultListen);
  let customMode = false;

  const select = node(
    "select",
    {
      id: inputID ? `${inputID}-preset` : undefined,
      className: "a-listen-select",
      "data-listen-preset": "",
      "aria-label": "监听地址",
    },
    node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")),
  );

  if (!input.placeholder) input.placeholder = "输入监听地址";

  function rebuildOptions() {
    setSelectOptions(select, options);
  }

  function applyVisibility(locked) {
    select.hidden = locked;
    select.disabled = locked;
    input.hidden = !locked && !customMode;
    if (label && inputID) {
      label.htmlFor = locked ? inputID : select.id;
    }
  }

  function sync() {
    const locked = Boolean(input.readOnly || input.disabled);
    if (locked) {
      customMode = false;
      applyVisibility(true);
      return;
    }
    const matched = matchListenPreset(input.value, options);
    if (matched === CUSTOM_LISTEN_PRESET) {
      customMode = true;
      select.value = CUSTOM_LISTEN_PRESET;
    } else if (customMode) {
      select.value = CUSTOM_LISTEN_PRESET;
    } else {
      select.value = matched;
    }
    applyVisibility(false);
  }

  rebuildOptions();
  input.before(select);
  sync();

  select.addEventListener("keydown", (event) => {
    const option = document.activeElement;
    if (event.key !== "Tab" || !select.matches(":open") || option?.tagName !== "OPTION" || !select.contains(option) || option.matches(":disabled")) return;
    if (select.value !== option.value) {
      select.value = option.value;
      select.dispatchEvent(new Event("change", { bubbles: true }));
    }
  });

  select.addEventListener("change", () => {
    if (input.readOnly || input.disabled) return;
    if (select.value === CUSTOM_LISTEN_PRESET) {
      customMode = true;
      applyVisibility(false);
      input.focus();
      input.select?.();
      return;
    }
    customMode = false;
    applyVisibility(false);
    if (input.value !== select.value) {
      input.value = select.value;
      input.dispatchEvent(new Event("input", { bubbles: true }));
      input.dispatchEvent(new Event("change", { bubbles: true }));
    }
  });

  function syncFromInput() {
    if (input.readOnly || input.disabled) return;
    if (!customMode) {
      const matched = matchListenPreset(input.value, options);
      if (matched === CUSTOM_LISTEN_PRESET) customMode = true;
      select.value = matched;
      applyVisibility(false);
    }
  }
  input.addEventListener("input", syncFromInput);
  input.addEventListener("change", syncFromInput);

  return {
    sync() {
      const locked = Boolean(input.readOnly || input.disabled);
      if (!locked && matchListenPreset(input.value, options) !== CUSTOM_LISTEN_PRESET) {
        customMode = false;
      }
      sync();
    },
    setCandidates(nextAddresses, nextAgent, nextDefault = defaultListen) {
      defaultListen = nextDefault;
      candidates = normalizeListenAddresses(nextAddresses, nextAgent);
      options = listenPresetOptions(candidates, defaultListen);
      rebuildOptions();
      if (matchListenPreset(input.value, options) !== CUSTOM_LISTEN_PRESET) {
        customMode = false;
      }
      sync();
    },
    hasAgentIP(value) {
      const trimmed = String(value || "").trim();
      return candidates.some((item) => item.address === trimmed);
    },
  };
}
