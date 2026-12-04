"use strict";

const form = document.querySelector("#check-form");
const keyInput = document.querySelector("#api-key");
const modelFieldset = document.querySelector("#model-fieldset");
const modelOptions = document.querySelector("#model-options");
const modelHelp = document.querySelector("#model-help");
const configStatus = document.querySelector("#config-status");
const selectionCount = document.querySelector("#selection-count");
const retryConfig = document.querySelector("#retry-config");
const runButton = document.querySelector("#run-check");
const runLabel = document.querySelector("#run-label");
const formError = document.querySelector("#form-error");
const outputStatus = document.querySelector("#output-status");
const resultsArea = document.querySelector("#results-area");
const emptyArt = document.querySelector("#empty-art");
const resultList = document.querySelector("#result-list");

const requestOptions = {
  credentials: "omit",
  mode: "same-origin",
  redirect: "error",
  cache: "no-store",
};
const statusLabels = new Map([
  ["match", "指纹匹配"],
  ["mismatch", "指纹不匹配"],
  ["inconclusive", "未能判定"],
  ["error", "检测出错"],
]);
const percentFormat = new Intl.NumberFormat("zh-CN", {
  style: "percent",
  maximumFractionDigits: 1,
});

let maxModels = 0;
let checkboxes = [];
let loadingConfig = false;
let runningCheck = false;

function element(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

async function readJSON(response) {
  return response.json().catch(() => null);
}

function serverError(value, key = "") {
  if (typeof value !== "string") return "";
  // Keep a key out of rendered text even if a server error echoes the request.
  return (key ? value.replaceAll(key, "[已隐藏]") : value).trim();
}

function updateSelection() {
  const count = checkboxes.filter((checkbox) => checkbox.checked).length;
  selectionCount.textContent = `已选 ${count} / ${maxModels}`;
  for (const checkbox of checkboxes) {
    checkbox.disabled = count >= maxModels && !checkbox.checked;
  }
}

async function loadConfig() {
  if (loadingConfig) return;
  loadingConfig = true;
  const focusRetry = document.activeElement === retryConfig;
  retryConfig.setAttribute("aria-disabled", "true");
  configStatus.textContent = "正在加载模型列表…";

  try {
    const response = globalThis.iqtestStatic
      ? await globalThis.iqtestStatic.config()
      : await fetch("./api/config", requestOptions);
    const data = await readJSON(response);
    if (!response.ok) {
      configStatus.textContent = serverError(data?.error) || "模型列表加载失败，请重试。";
      retryConfig.hidden = false;
      return;
    }
    if (!Array.isArray(data?.models) || data.models.length === 0 ||
        !data.models.every((model) => typeof model === "string" && model.trim()) ||
        !Number.isInteger(data.max_models_per_run) || data.max_models_per_run < 1) {
      configStatus.textContent = "未能读取可用的模型列表，请重新加载。";
      retryConfig.hidden = false;
      return;
    }

    const models = [...new Set(data.models)];
    maxModels = Math.min(data.max_models_per_run, models.length);
    const options = document.createDocumentFragment();
    checkboxes = models.map((model) => {
      const label = element("label", "model-option");
      const checkbox = element("input");
      checkbox.type = "checkbox";
      checkbox.value = model;
      label.append(checkbox, element("span", "", model));
      options.append(label);
      return checkbox;
    });
    modelOptions.replaceChildren(options);
    modelHelp.textContent = `每轮可检测 1 至 ${maxModels} 个模型。`;
    updateSelection();
    selectionCount.hidden = false;
    modelFieldset.disabled = false;
    runButton.disabled = false;
    configStatus.textContent = "";
    if (focusRetry && document.activeElement === retryConfig) checkboxes[0].focus();
    retryConfig.hidden = true;
  } catch {
    configStatus.textContent = "无法加载模型列表，请检查网络后重试。";
    retryConfig.hidden = false;
  } finally {
    retryConfig.removeAttribute("aria-disabled");
    loadingConfig = false;
  }
}

function showFormError(message) {
  formError.hidden = !message;
  formError.textContent = message;
}

function addMetric(metrics, label, value) {
  const item = element("div");
  item.append(element("dt", "", label), element("dd", "", value));
  metrics.append(item);
}

function isCount(value) {
  return Number.isInteger(value) && value >= 0;
}

function renderResult(result, key) {
  const card = element("li", "result");
  const heading = element("div", "result-heading");
  heading.append(
    element("h3", "", result.model),
    element("span", `result-status status-${result.status}`, statusLabels.get(result.status)),
  );
  card.append(heading);

  const metrics = element("dl", "result-metrics");
  const predicted = serverError(result.predicted_model, key);
  if (predicted) addMetric(metrics, "指纹最接近", predicted);
  if (Number.isFinite(result.confidence) && result.confidence >= 0 && result.confidence <= 1) {
    addMetric(metrics, "指纹匹配分数", percentFormat.format(result.confidence));
  }
  const parsed = isCount(result.parsed_count);
  const expected = isCount(result.expected_count);
  if (parsed && expected) {
    addMetric(metrics, "已解析 / 预期样本", `${result.parsed_count} / ${result.expected_count}`);
  } else if (parsed) {
    addMetric(metrics, "已解析样本", result.parsed_count);
  } else if (expected) {
    addMetric(metrics, "预期样本", result.expected_count);
  }
  if (isCount(result.elapsed_ms)) addMetric(metrics, "耗时", `${result.elapsed_ms} ms`);
  if (metrics.hasChildNodes()) card.append(metrics);

  const detail = serverError(result.error, key);
  if (detail) card.append(element("p", "result-note", detail));
  if (result.status === "mismatch") {
    card.append(element("p", "result-note", "建议稍后重复检测，结合多次采样结果判断。"));
  }
  return card;
}

async function checkModels(event) {
  event.preventDefault();
  if (runningCheck || maxModels === 0) return;
  showFormError("");

  const key = keyInput.value.trim();
  if (!/^[!-~]{1,512}$/.test(key) || key.includes(",")) {
    showFormError("请输入有效格式的 API 密钥。");
    keyInput.focus();
    return;
  }
  const models = checkboxes.filter((checkbox) => checkbox.checked).map((checkbox) => checkbox.value);
  if (models.length < 1 || models.length > maxModels) {
    showFormError(`请选择 1 至 ${maxModels} 个待检测模型。`);
    checkboxes[0].focus();
    return;
  }

  runningCheck = true;
  modelFieldset.disabled = true;
  keyInput.readOnly = true;
  runButton.setAttribute("aria-disabled", "true");
  runLabel.textContent = "检测中…";
  resultsArea.setAttribute("aria-busy", "true");
  outputStatus.textContent = `正在检测 ${models.length} 个模型，请稍候…`;
  resultList.hidden = true;
  resultList.replaceChildren();
  emptyArt.hidden = false;

  try {
    const response = globalThis.iqtestStatic
      ? await globalThis.iqtestStatic.check(key, models)
      : await fetch("./api/check", {
          ...requestOptions,
          method: "POST",
          headers: {
            "Authorization": `Bearer ${key}`,
            "Content-Type": "application/json",
          },
          body: JSON.stringify({ models }),
        });
    const data = await readJSON(response);
    if (!response.ok) {
      showFormError(serverError(data?.error, key) || `检测请求失败（HTTP ${response.status}），请稍后重试。`);
      outputStatus.textContent = "未收到本轮检测结果。";
      return;
    }

    const results = data?.results;
    if (!Array.isArray(results) || results.length !== models.length ||
        !results.every((result) => models.includes(result?.model) && statusLabels.has(result.status)) ||
        new Set(results.map((result) => result.model)).size !== models.length) {
      showFormError("检测服务返回了无法识别的结果，请稍后重试。");
      outputStatus.textContent = "未收到有效的检测结果。";
      return;
    }
    resultList.replaceChildren(...results.map((result) => renderResult(result, key)));
    resultList.hidden = false;
    emptyArt.hidden = true;
    outputStatus.textContent = `检测完成，已收到 ${results.length} 个模型的结果。`;
  } catch {
    showFormError("无法完成检测请求，请检查网络后重试。");
    outputStatus.textContent = "未收到本轮检测结果。";
  } finally {
    runningCheck = false;
    modelFieldset.disabled = false;
    keyInput.readOnly = false;
    runButton.removeAttribute("aria-disabled");
    runLabel.textContent = "开始检测";
    resultsArea.setAttribute("aria-busy", "false");
  }
}

form.addEventListener("submit", checkModels);
retryConfig.addEventListener("click", loadConfig);
modelOptions.addEventListener("change", () => {
  updateSelection();
  showFormError("");
});
keyInput.addEventListener("input", () => showFormError(""));
window.addEventListener("pagehide", () => { keyInput.value = ""; });
loadConfig();
