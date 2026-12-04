"use strict";

const form = document.querySelector("#settings");
const fieldset = document.querySelector("#config-fields");
const saveButton = document.querySelector("#save");
const reloadButton = document.querySelector("#reload");
const verifyButton = document.querySelector("#verify-save");
const configStatus = document.querySelector("#config-status");
const groupOptions = document.querySelector("#group-options");
const groupStatus = document.querySelector("#groups-status");
const discoveryError = document.querySelector("#discovery-error");
const runtimeLabel = document.querySelector("#runtime-label");
const runtimeConfigured = document.querySelector("#runtime-configured");
const runtimeNext = document.querySelector("#runtime-next");
const runtimeCount = document.querySelector("#runtime-count");
const runtimePath = document.querySelector("#runtime-path");
const runtimeMessage = document.querySelector("#runtime-message");
const runtimeError = document.querySelector("#runtime-error");

const defaults = Object.freeze({
  enabled: false,
  group_ids: [],
  models: [],
  interval: "30m",
  history_window: "168h",
  listen: "127.0.0.1:8099",
  history_file: "",
});
const fields = {
  enabled: document.querySelector("#enabled"),
  group_ids: document.querySelector("#group-ids"),
  models: document.querySelector("#models"),
  interval: document.querySelector("#interval"),
  history_window: document.querySelector("#history-window"),
  listen: document.querySelector("#listen"),
  history_file: document.querySelector("#history-file"),
};
const textFields = ["interval", "history_window", "listen", "history_file"];
const dateFormat = new Intl.DateTimeFormat("zh-CN", { dateStyle: "medium", timeStyle: "short" });

// Sub2API serves the sandboxed iframe and its parent from the same site. The
// iframe's own opaque origin does not change the origin of the document URL.
const parentOrigin = window.location.origin;
const bridgeToken = new URLSearchParams(window.location.hash.slice(1)).get("bridge_token");
const pending = new Map();
const requestPrefix = Array.from(crypto.getRandomValues(new Uint32Array(2)), (part) => part.toString(16)).join("-");
let requestSequence = 0;
let disposed = false;
let observer;
let announcedHeight = 0;
let pollTimer;
let configLoaded = false;
let loading = false;
let saving = false;
let verifying = false;
let checking = false;
let unconfirmedConfig = null;
let discoveredGroups = new Map();

class BridgeTimeout extends Error {}
class HostError extends Error {}

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function safeMessage(value) {
  if (typeof value !== "string") return "";
  let message = value;
  if (bridgeToken) message = message.replaceAll(bridgeToken, "[已隐藏]");
  return message.replace(/\bBearer\s+[a-z0-9._~+/=-]+/gi, "Bearer [已隐藏]")
    .replace(/\bsk-[a-z0-9_-]+/gi, "[已隐藏]")
    .replace(/\b(?:[\w-]*(?:key|token)|authorization)\s*[:=]\s*(?:"[^"]*"|'[^']*'|[^\s,;，。；、！？：]+)/gi, "[已隐藏]")
    .replace(/[\u0000-\u001f\u007f]/g, " ").trim().slice(0, 240);
}

function post(type, payload = {}) {
  window.parent.postMessage({
    source: "sub2api-plugin-ui",
    bridge_token: bridgeToken,
    type,
    ...payload,
  }, parentOrigin);
}

function request(type, payload = {}, timeout = 12_000) {
  return new Promise((resolve, reject) => {
    if (disposed) {
      reject(new Error("Plugin UI closed"));
      return;
    }
    const requestID = `${requestPrefix}-${++requestSequence}`;
    const timer = window.setTimeout(() => {
      pending.delete(requestID);
      reject(new BridgeTimeout("Plugin Bridge timeout"));
    }, timeout);
    pending.set(requestID, { type, resolve, reject, timer });
    try {
      post(type, { ...payload, request_id: requestID });
    } catch {
      window.clearTimeout(timer);
      pending.delete(requestID);
      reject(new Error("Plugin Bridge unavailable"));
    }
  });
}

function receive(event) {
  const response = event.data;
  if (disposed || event.source !== window.parent || event.origin !== parentOrigin || !isObject(response) ||
      response.source !== "sub2api-plugin-host" || response.bridge_token !== bridgeToken ||
      typeof response.request_id !== "string" || typeof response.ok !== "boolean") return;

  const entry = pending.get(response.request_id);
  if (!entry || response.type !== `${entry.type}.result`) return;
  pending.delete(response.request_id);
  window.clearTimeout(entry.timer);
  if (response.ok) entry.resolve(response);
  else entry.reject(new HostError(safeMessage(response.error)));
}

function setConfigStatus(text, error = false) {
  configStatus.textContent = text;
  configStatus.classList.toggle("is-error", error);
}

function updateControls() {
  fieldset.disabled = !configLoaded || loading || saving || verifying;
  saveButton.disabled = fieldset.disabled;
  reloadButton.disabled = loading || saving || verifying;
  verifyButton.disabled = loading || saving || verifying;
  verifyButton.hidden = unconfirmedConfig === null;
}

function normalizeGroupID(value) {
  if (typeof value !== "string" || !/^\d+$/.test(value)) return null;
  const id = value.replace(/^0+/, "");
  if (!id || id.length > 19 || (id.length === 19 && id > "9223372036854775807")) return null;
  return id;
}

function splitValues(value) {
  return value.split(/[\r\n,，]+/).map((item) => item.trim()).filter(Boolean);
}

function distinctStrings(values) {
  return [...new Set(values.filter((value) => typeof value === "string").map((value) => value.trim()).filter(Boolean))];
}

function normalizeConfig(config) {
  if (!isObject(config)) throw new Error("Invalid plugin configuration");
  const normalized = {
    enabled: typeof config.enabled === "boolean" ? config.enabled : defaults.enabled,
    group_ids: Array.isArray(config.group_ids)
      ? [...new Set(config.group_ids.map((id) => normalizeGroupID(typeof id === "string" ? id.trim() : id)).filter(Boolean))]
      : [],
    models: Array.isArray(config.models) ? distinctStrings(config.models) : [],
  };
  for (const name of textFields) {
    normalized[name] = (typeof config[name] === "string" && config[name].trim()) || defaults[name];
  }
  return normalized;
}

function readConfig(config) {
  const normalized = normalizeConfig(config);
  fields.enabled.checked = normalized.enabled;
  for (const name of textFields) fields[name].value = normalized[name];
  fields.group_ids.value = normalized.group_ids.join(", ");
  fields.models.value = normalized.models.join("\n");
  renderGroups();
}

const durationUnits = Object.freeze({
  ns: 1n, us: 1_000n, "µs": 1_000n, "μs": 1_000n, ms: 1_000_000n,
  s: 1_000_000_000n, m: 60_000_000_000n, h: 3_600_000_000_000n,
});

function durationNanoseconds(value) {
  if (value === "0") return 0n;
  if (value.length > 256) return null;
  const parts = value.matchAll(/(?:(\d+)(?:\.(\d*))?|\.(\d+))(ns|us|µs|μs|ms|s|m|h)/g);
  let position = /^[+-]/.test(value) ? 1 : 0;
  let total = 0n;
  for (const part of parts) {
    if (part.index !== position) return null;
    position += part[0].length;
    const unit = durationUnits[part[4]];
    const fraction = part[2] || part[3];
    total += BigInt(part[1] || "0") * unit;
    if (fraction) total += (BigInt(fraction) * unit) / (10n ** BigInt(fraction.length));
  }
  return position === value.length ? (value.startsWith("-") ? -total : total) : null;
}

function sameConfig(actual, expected) {
  const a = normalizeConfig(actual);
  const b = normalizeConfig(expected);
  const sameArray = (left, right) => left.length === right.length && left.every((value, index) => value === right[index]);
  const defaultModels = (models) => models.length ? models : ["gpt-6-sol"];
  if (a.enabled !== b.enabled || !sameArray(a.group_ids.sort(), b.group_ids.sort()) ||
      !sameArray(defaultModels(a.models), defaultModels(b.models))) return false;
  return textFields.every((name) => {
    if (a[name] === b[name]) return true;
    if (name !== "interval" && name !== "history_window") return false;
    const nanos = durationNanoseconds(a[name]);
    return nanos !== null && nanos === durationNanoseconds(b[name]);
  });
}

async function loadConfig() {
  if (loading || saving || verifying || disposed) return;
  loading = true;
  updateControls();
  setConfigStatus("正在加载配置…");
  try {
    const response = await request("config.load");
    readConfig(response.config);
    configLoaded = true;
    reloadButton.hidden = true;
    setConfigStatus("配置已加载。");
  } catch {
    if (!disposed) {
      configLoaded = false;
      reloadButton.hidden = false;
      setConfigStatus("无法加载配置，请重新加载。", true);
    }
  } finally {
    loading = false;
    if (!disposed) updateControls();
  }
}

async function verifySavedConfig(config) {
  verifying = true;
  updateControls();
  setConfigStatus("正在核对已保存的配置…");
  try {
    const response = await request("config.load");
    if (sameConfig(response.config, config)) {
      unconfirmedConfig = null;
      setConfigStatus("已核对，当前配置与本次提交一致。");
      void refreshRuntime();
    } else {
      setConfigStatus("保存结果暂未确认。完成 Sub2API 二次验证后，可再次核对配置。", true);
    }
  } catch (error) {
    if (!disposed) setConfigStatus(error instanceof HostError && error.message || "无法核对已保存配置，请重试。", true);
  } finally {
    verifying = false;
    if (!disposed) updateControls();
  }
}

async function saveConfig() {
  if (!configLoaded || loading || saving || verifying || disposed) return;
  if (!form.reportValidity()) return;

  const ids = splitValues(fields.group_ids.value).map(normalizeGroupID);
  if (ids.includes(null)) {
    setConfigStatus("分组 ID 必须为正整数，多个 ID 请用逗号分隔。", true);
    fields.group_ids.focus();
    return;
  }
  const config = {
    enabled: fields.enabled.checked,
    group_ids: [...new Set(ids)],
    models: [...new Set(splitValues(fields.models.value))],
  };
  for (const name of textFields) config[name] = fields[name].value.trim();

  unconfirmedConfig = null;
  saving = true;
  updateControls();
  setConfigStatus("正在保存配置，请完成 Sub2API 的二次验证…");
  try {
    // The host can stop tracking the save response after 30 seconds, while its
    // confirmation dialog and write are still in flight.
    const response = await request("config.save", { config }, 31_000);
    readConfig(response.config);
    setConfigStatus("配置已保存。");
    void refreshRuntime();
  } catch (error) {
    if (disposed) return;
    if (error instanceof BridgeTimeout) {
      unconfirmedConfig = config;
      await verifySavedConfig(config);
    } else {
      const detail = error instanceof HostError && error.message;
      setConfigStatus(detail || "保存未确认，请检查配置和二次验证状态后重试。", true);
    }
  } finally {
    saving = false;
    if (!disposed) updateControls();
  }
}

function readStatusJSON(value) {
  if (typeof value !== "string" || value.length > 262_144) return {};
  try {
    const snapshot = JSON.parse(value);
    return isObject(snapshot) ? snapshot : {};
  } catch {
    return {};
  }
}

function readDiscoveredGroups(value) {
  const groups = new Map();
  if (!Array.isArray(value)) return groups;
  for (const group of value) {
    if (!isObject(group)) continue;
    const id = normalizeGroupID(group.id);
    if (!id) continue;
    const name = safeMessage(group.name) || `分组 #${id}`;
    const count = group.schedulable_accounts;
    groups.set(id, { id, name, count: Number.isSafeInteger(count) && count >= 0 ? count : null });
  }
  return groups;
}

function renderGroups() {
  const selected = new Set(splitValues(fields.group_ids.value).map(normalizeGroupID).filter(Boolean));
  const currentFocus = groupOptions.contains(document.activeElement) ? document.activeElement.value : undefined;
  const visibleGroups = new Map(discoveredGroups);
  for (const id of selected) {
    if (!visibleGroups.has(id)) visibleGroups.set(id, { id, name: `分组 #${id}`, count: null });
  }
  const list = document.createDocumentFragment();
  let focusTarget;
  for (const group of visibleGroups.values()) {
    const label = document.createElement("label");
    label.className = "group-option";
    const choice = document.createElement("input");
    choice.type = "checkbox";
    choice.value = group.id;
    choice.checked = selected.has(group.id);
    const title = document.createElement("span");
    title.className = "group-name";
    title.textContent = group.name;
    const details = document.createElement("small");
    details.className = "hint group-detail";
    details.textContent = group.count === null ? `ID ${group.id}` : `ID ${group.id} · 可调度账号 ${group.count}`;
    label.append(choice, title, details);
    list.append(label);
    if (group.id === currentFocus) focusTarget = choice;
  }
  groupOptions.replaceChildren(list);
  groupOptions.hidden = visibleGroups.size === 0;
  focusTarget?.focus({ preventScroll: true });
}

function setDiagnostic(element, value) {
  const message = safeMessage(value);
  if (element.textContent !== message) element.textContent = message;
  element.hidden = !message;
}

function renderRuntime(result) {
  if (!isObject(result)) throw new Error("Invalid plugin runtime status");
  const snapshot = readStatusJSON(result.status_json);
  const runtimeIssue = safeMessage(snapshot.runtime_error);
  if (result.healthy !== true || runtimeIssue) runtimeLabel.textContent = "运行时异常";
  else if (snapshot.running === true) runtimeLabel.textContent = "检测进行中";
  else runtimeLabel.textContent = "运行时就绪";
  runtimeLabel.classList.toggle("is-error", result.healthy !== true || Boolean(runtimeIssue));

  runtimeConfigured.textContent = typeof snapshot.configured === "boolean"
    ? (snapshot.configured ? "已配置" : "待配置")
    : "—";
  const next = typeof snapshot.next_run_at === "string" ? Date.parse(snapshot.next_run_at) : NaN;
  runtimeNext.textContent = Number.isFinite(next) ? dateFormat.format(next) : "—";
  runtimeCount.textContent = Number.isSafeInteger(snapshot.total_runs) && snapshot.total_runs >= 0
    ? String(snapshot.total_runs)
    : "—";
  runtimePath.textContent = typeof snapshot.report_path === "string" && /^\/(?:[\w.-]+\/)+$/.test(snapshot.report_path)
    ? safeMessage(snapshot.report_path)
    : "/iqtest/";
  setDiagnostic(runtimeMessage, snapshot.message || result.message);
  setDiagnostic(runtimeError, runtimeIssue);
  setDiagnostic(discoveryError, snapshot.discovery_error);

  discoveredGroups = readDiscoveredGroups(snapshot.groups);
  let summary = "尚未发现可用分组。";
  if (discoveredGroups.size) summary = `已发现 ${discoveredGroups.size} 个 OpenAI OAuth 分组。`;
  else if (!discoveryError.hidden) summary = "暂时无法发现分组，可手动填写 ID。";
  if (groupStatus.textContent !== summary) groupStatus.textContent = summary;
  renderGroups();
}

async function refreshRuntime() {
  window.clearTimeout(pollTimer);
  if (disposed || document.hidden || checking) return;
  checking = true;
  try {
    const response = await request("plugin.status");
    renderRuntime(response.result);
  } catch {
    if (!disposed) {
      runtimeLabel.textContent = "暂时无法读取";
      runtimeLabel.classList.add("is-error");
      runtimeConfigured.textContent = "—";
      runtimeNext.textContent = "—";
      runtimeCount.textContent = "—";
      runtimeMessage.hidden = true;
      runtimeError.hidden = true;
      groupStatus.textContent = discoveredGroups.size ? "暂时无法刷新，正在显示上次发现的分组。" : "暂时无法读取可用分组，可手动填写 ID。";
    }
  } finally {
    checking = false;
    if (!disposed && !document.hidden) pollTimer = window.setTimeout(refreshRuntime, 15_000);
  }
}

function announceHeight() {
  const height = Math.ceil(document.querySelector("main").getBoundingClientRect().height);
  if (!disposed && height > 0 && height !== announcedHeight) {
    announcedHeight = height;
    post("ui.resize", { height });
  }
}

function cleanup() {
  disposed = true;
  unconfirmedConfig = null;
  observer?.disconnect();
  window.clearTimeout(pollTimer);
  window.removeEventListener("message", receive);
  document.removeEventListener("visibilitychange", refreshRuntime);
  for (const entry of pending.values()) {
    window.clearTimeout(entry.timer);
    entry.reject(new Error("Plugin UI closed"));
  }
  pending.clear();
}

// Sub2API's sandbox omits allow-forms, so the browser suppresses submit events.
saveButton.addEventListener("click", saveConfig);
reloadButton.addEventListener("click", loadConfig);
verifyButton.addEventListener("click", () => {
  if (unconfirmedConfig && !loading && !saving && !verifying && !disposed) void verifySavedConfig(unconfirmedConfig);
});
fields.group_ids.addEventListener("input", renderGroups);
groupOptions.addEventListener("change", (event) => {
  const option = event.target;
  const id = normalizeGroupID(option.value);
  if (!id || option.type !== "checkbox") return;
  const values = new Set(splitValues(fields.group_ids.value).map((value) => normalizeGroupID(value) || value));
  if (option.checked) values.add(id);
  else values.delete(id);
  fields.group_ids.value = [...values].join(", ");
  renderGroups();
});
if (window.parent === window || !bridgeToken || !["http:", "https:"].includes(window.location.protocol)) {
  setConfigStatus("请从 Sub2API 管理后台打开插件配置页。", true);
  runtimeLabel.textContent = "等待宿主连接";
} else {
  window.addEventListener("message", receive);
  window.addEventListener("pagehide", cleanup, { once: true });
  document.addEventListener("visibilitychange", refreshRuntime);
  post("sub2api.plugin.ready");
  if (typeof ResizeObserver === "function") {
    observer = new ResizeObserver(announceHeight);
    observer.observe(document.querySelector("main"));
  } else {
    announceHeight();
  }
  void loadConfig();
  void refreshRuntime();
}
