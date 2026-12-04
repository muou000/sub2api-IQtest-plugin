"use strict";

const form = document.querySelector("#settings");
const fieldset = document.querySelector("#config-fields");
const saveButton = document.querySelector("#save");
const reloadButton = document.querySelector("#reload");
const configStatus = document.querySelector("#config-status");
const keyHint = document.querySelector("#key-hint");
const runtimeLabel = document.querySelector("#runtime-label");
const runtimeConfigured = document.querySelector("#runtime-configured");
const runtimeNext = document.querySelector("#runtime-next");
const runtimeCount = document.querySelector("#runtime-count");
const runtimePath = document.querySelector("#runtime-path");
const runtimeMessage = document.querySelector("#runtime-message");

const defaults = Object.freeze({
  enabled: false,
  gateway_url: "http://127.0.0.1:8080",
  models: [],
  interval: "30m",
  history_window: "168h",
  listen: "127.0.0.1:8099",
  history_file: "",
});
const fields = {
  enabled: document.querySelector("#enabled"),
  gateway_url: document.querySelector("#gateway-url"),
  api_key: document.querySelector("#api-key"),
  models: document.querySelector("#models"),
  interval: document.querySelector("#interval"),
  history_window: document.querySelector("#history-window"),
  listen: document.querySelector("#listen"),
  history_file: document.querySelector("#history-file"),
};
const textFields = ["gateway_url", "interval", "history_window", "listen", "history_file"];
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
let checking = false;
let savedKey = "";
let keyBeingSaved = "";

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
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
      reject(new Error("Plugin Bridge timeout"));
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
  else entry.reject(new Error("Plugin Bridge request failed"));
}

function setConfigStatus(text, error = false) {
  configStatus.textContent = text;
  configStatus.classList.toggle("is-error", error);
}

function updateControls() {
  fieldset.disabled = !configLoaded || loading || saving;
  saveButton.disabled = fieldset.disabled;
  reloadButton.disabled = loading || saving;
}

function readConfig(config, submittedKey = "") {
  if (!isObject(config)) throw new Error("Invalid plugin configuration");
  fields.enabled.checked = typeof config.enabled === "boolean" ? config.enabled : defaults.enabled;
  for (const name of textFields) {
    fields[name].value = typeof config[name] === "string" ? config[name] : defaults[name];
  }
  const models = Array.isArray(config.models) ? config.models : defaults.models;
  fields.models.value = models.filter((model) => typeof model === "string").join("\n");
  savedKey = typeof config.api_key === "string" ? config.api_key : submittedKey;
  fields.api_key.value = "";
  keyHint.textContent = savedKey
    ? "已配置密钥。留空沿用已保存的密钥。"
    : "请使用有权限访问下方模型的专用密钥。";
}

async function loadConfig() {
  if (loading || saving || disposed) return;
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

async function saveConfig(event) {
  event.preventDefault();
  if (!configLoaded || loading || saving || disposed) return;

  const models = [...new Set(fields.models.value.split(/[\r\n,，]+/).map((model) => model.trim()).filter(Boolean))];
  const apiKey = fields.api_key.value.trim() || savedKey;
  const enabled = fields.enabled.checked;
  if (enabled && (!apiKey || models.length === 0)) {
    setConfigStatus("启用定时检测前，请填写 API 密钥和检测模型。", true);
    (apiKey ? fields.models : fields.api_key).focus();
    return;
  }

  const config = { enabled, models };
  for (const name of textFields) config[name] = fields[name].value.trim();
  // Saving replaces the configuration as a whole. Keep a previously loaded
  // credential in memory and carry it forward when the password field is blank.
  if (apiKey) config.api_key = apiKey;

  keyBeingSaved = apiKey;
  saving = true;
  updateControls();
  setConfigStatus("正在保存配置，请完成 Sub2API 的二次验证…");
  try {
    const response = await request("config.save", { config }, 32_000);
    readConfig(response.config, apiKey);
    setConfigStatus("配置已保存。");
    void refreshRuntime();
  } catch {
    if (!disposed) setConfigStatus("保存未确认，请检查配置和二次验证状态后重试。", true);
  } finally {
    keyBeingSaved = "";
    saving = false;
    if (!disposed) updateControls();
  }
}

function readStatusJSON(value) {
  if (typeof value !== "string" || value.length > 16_384) return {};
  try {
    const snapshot = JSON.parse(value);
    return isObject(snapshot) ? snapshot : {};
  } catch {
    return {};
  }
}

function sanitizedStatusMessage(value) {
  if (typeof value !== "string") return "";
  let message = value;
  for (const credential of [savedKey, keyBeingSaved, fields.api_key.value.trim()]) {
    if (credential) message = message.replaceAll(credential, "[已隐藏]");
  }
  return message.replace(/\bBearer\s+[^\s,;]+/gi, "Bearer [已隐藏]")
    .replace(/\bsk-[a-z0-9_-]+/gi, "[已隐藏]")
    .replace(/[\u0000-\u001f\u007f]/g, " ").trim().slice(0, 240);
}

function renderRuntime(result) {
  if (!isObject(result)) throw new Error("Invalid plugin runtime status");
  const snapshot = readStatusJSON(result.status_json);
  if (result.healthy !== true) runtimeLabel.textContent = "运行时不可用";
  else if (snapshot.running === true) runtimeLabel.textContent = "检测进行中";
  else runtimeLabel.textContent = "运行时就绪";
  runtimeLabel.classList.toggle("is-error", result.healthy !== true);

  runtimeConfigured.textContent = typeof snapshot.configured === "boolean"
    ? (snapshot.configured ? "已配置" : "待配置")
    : "—";
  const next = typeof snapshot.next_run_at === "string" ? Date.parse(snapshot.next_run_at) : NaN;
  runtimeNext.textContent = Number.isFinite(next) ? dateFormat.format(next) : "—";
  runtimeCount.textContent = Number.isSafeInteger(snapshot.total_runs) && snapshot.total_runs >= 0
    ? String(snapshot.total_runs)
    : "—";
  runtimePath.textContent = typeof snapshot.report_path === "string" && /^\/(?:[\w.-]+\/)+$/.test(snapshot.report_path)
    ? sanitizedStatusMessage(snapshot.report_path)
    : "/iqtest/";
  runtimeMessage.textContent = configLoaded
    ? sanitizedStatusMessage(snapshot.message) || sanitizedStatusMessage(result.message)
    : "";
  runtimeMessage.hidden = !runtimeMessage.textContent;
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
  savedKey = "";
  keyBeingSaved = "";
  fields.api_key.value = "";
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

form.addEventListener("submit", saveConfig);
reloadButton.addEventListener("click", loadConfig);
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
  // Read the saved credential before presenting status text that might include it.
  void loadConfig().then(refreshRuntime);
}
