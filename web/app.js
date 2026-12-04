"use strict";

const scheduleStatus = document.querySelector("#schedule-status");
const schedule = document.querySelector("#schedule");
const interval = document.querySelector("#interval");
const historyWindow = document.querySelector("#window");
const nextRun = document.querySelector("#next-run");
const models = document.querySelector("#models");
const modelList = document.querySelector("#model-list");
const historyTitle = document.querySelector("#history-title");
const updated = document.querySelector("#updated");
const errorNotice = document.querySelector("#load-error");
const errorMessage = document.querySelector("#error-message");
const retry = document.querySelector("#retry");
const historyContent = document.querySelector("#history-content");
const historyState = document.querySelector("#history-state");
const batches = document.querySelector("#batches");
const pagination = document.querySelector("#pagination");
const previous = document.querySelector("#previous");
const next = document.querySelector("#next");
const pageLabel = document.querySelector("#page-label");

const statuses = new Map([
  ["match", "指纹匹配"],
  ["available", "可用 · 待校准"],
  ["mismatch", "指纹不匹配"],
  ["inconclusive", "未能判定"],
  ["error", "检测出错"],
]);
const dateTime = new Intl.DateTimeFormat("zh-CN", {
  year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
});
const clock = new Intl.DateTimeFormat("zh-CN", { hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" });
const percent = new Intl.NumberFormat("zh-CN", { style: "percent", maximumFractionDigits: 1 });
const timeZone = dateTime.resolvedOptions().timeZone;
if (timeZone) document.querySelector("#timezone").textContent = `显示时区 ${timeZone}`;

let snapshot = null;
let request = null;
let retryPage = 1;
let refreshTimer;

function element(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

function readTime(value) {
  const ms = typeof value === "string" ? Date.parse(value) : NaN;
  if (!Number.isFinite(ms)) return element("span", "", "—");
  const time = element("time", "", dateTime.format(ms));
  time.dateTime = new Date(ms).toISOString();
  return time;
}

function formatDuration(seconds) {
  if (!Number.isFinite(seconds) || seconds <= 0) return "—";
  let remaining = Math.round(seconds);
  const parts = [];
  for (const [size, unit] of [[86_400, "天"], [3600, "小时"], [60, "分钟"], [1, "秒"]]) {
    const count = Math.floor(remaining / size);
    if (count > 0) parts.push(`${count} ${unit}`);
    remaining %= size;
  }
  return parts.join(" ") || "不足 1 秒";
}

function isCount(number) {
  return Number.isSafeInteger(number) && number >= 0;
}

function addMetric(metrics, title, value) {
  const item = element("div");
  item.append(element("dt", "", title), element("dd", "", value));
  metrics.append(item);
}

function renderResult(result) {
  const item = element("li", "result");
  const heading = element("div", "result-heading");
  const status = statuses.has(result.status) ? result.status : "inconclusive";
  heading.append(
    element("h4", "", result.model),
    element("span", `result-status status-${status}`, statuses.get(status)),
  );
  item.append(heading);

  const metrics = element("dl", "result-metrics");
  if (typeof result.predicted_model === "string" && result.predicted_model) {
    addMetric(metrics, "指纹最接近", result.predicted_model);
  }
  if (Number.isFinite(result.confidence) && result.confidence >= 0 && result.confidence <= 1) {
    addMetric(metrics, "指纹匹配分数", percent.format(result.confidence));
  }
  if (isCount(result.parsed_count) && isCount(result.expected_count)) {
    addMetric(metrics, "已解析 / 预期样本", `${result.parsed_count} / ${result.expected_count}`);
  } else if (isCount(result.parsed_count)) {
    addMetric(metrics, "已解析样本", String(result.parsed_count));
  } else if (isCount(result.expected_count)) {
    addMetric(metrics, "预期样本", String(result.expected_count));
  }
  if (isCount(result.elapsed_ms)) addMetric(metrics, "耗时", `${result.elapsed_ms} ms`);
  if (metrics.children.length) item.append(metrics);
  if (typeof result.note === "string" && result.note) {
    item.append(element("p", "result-note", result.note));
  }
  if (typeof result.error === "string" && result.error) {
    item.append(element("p", "result-note", result.error));
  }
  return item;
}

function renderBatch(record) {
  const item = element("li", "batch");
  const header = element("div", "batch-heading");
  const title = element("h3");
  title.append(element("span", "batch-label", "开始于"), readTime(record.started_at));
  const completed = element("p", "batch-completed");
  completed.append(element("span", "batch-label", "完成于"), readTime(record.completed_at));
  header.append(title, completed);
  item.append(header);
  if (record.results.length) {
    const list = element("ul", "results");
    list.setAttribute("aria-label", "本轮模型结果");
    list.append(...record.results.map(renderResult));
    item.append(list);
  } else {
    item.append(element("p", "result-note", "本轮暂无模型结果。"));
  }
  return item;
}

function pageCount(data) {
  return Math.max(1, Math.ceil(data.total_runs / data.page_size));
}

function render(data) {
  const label = data.running ? "检测进行中" : "等待下次检测";
  if (scheduleStatus.textContent !== label) scheduleStatus.textContent = label;
  scheduleStatus.classList.toggle("is-running", data.running);
  scheduleStatus.hidden = false;
  interval.textContent = formatDuration(data.interval_seconds);
  historyWindow.textContent = formatDuration(data.history_window_seconds);
  nextRun.replaceChildren(readTime(data.next_run_at));
  schedule.hidden = false;
  modelList.replaceChildren(...data.models.map((model) => element("li", "", model)));
  models.hidden = data.models.length === 0;

  if (JSON.stringify(snapshot?.records) !== JSON.stringify(data.records)) {
    batches.replaceChildren(...data.records.map(renderBatch));
  }
  batches.hidden = data.records.length === 0;
  historyState.hidden = data.records.length > 0;
  if (!historyState.hidden) {
    const message = data.running ? "检测进行中，完成后将在此显示。" : "保留时段内暂无检测记录。";
    if (historyState.textContent !== message) historyState.textContent = message;
  }

  const maxPage = pageCount(data);
  const pageText = `第 ${data.page} / ${maxPage} 页，${data.total_runs} 轮检测`;
  if (pageLabel.textContent !== pageText) pageLabel.textContent = pageText;
  pagination.hidden = maxPage === 1;
  updated.textContent = `更新于 ${clock.format(new Date())}`;
  updated.hidden = false;
}

function validate(data) {
  if (!Array.isArray(data?.models) || !data.models.every((model) => typeof model === "string") ||
      typeof data.running !== "boolean" || !isCount(data.total_runs) ||
      !Number.isSafeInteger(data.page) || data.page < 1 || !Number.isSafeInteger(data.page_size) || data.page_size < 1) {
    throw new Error("Invalid history metadata");
  }
  if (data.records === null && data.total_runs === 0) data.records = [];
  if (!Array.isArray(data.records) || !data.records.every((record) =>
    Array.isArray(record?.results) && record.results.every((result) => typeof result?.model === "string"))) {
    throw new Error("Invalid history records");
  }
  return data;
}

function updateControls() {
  const navigating = Boolean(request && !request.quiet);
  previous.setAttribute("aria-disabled", String(navigating || !snapshot || snapshot.page <= 1));
  next.setAttribute("aria-disabled", String(navigating || !snapshot || snapshot.page >= pageCount(snapshot)));
  retry.setAttribute("aria-disabled", String(navigating));
  historyContent.setAttribute("aria-busy", String(navigating));
}

function queueRefresh() {
  clearTimeout(refreshTimer);
  if (!document.hidden && !request && (!snapshot || snapshot.page === 1)) {
    refreshTimer = setTimeout(() => loadPage(1, true), snapshot?.running ? 5_000 : 30_000);
  }
}

async function loadPage(page, quiet = false) {
  clearTimeout(refreshTimer);
  request?.controller.abort();
  const controller = new AbortController();
  const pending = { controller, quiet };
  request = pending;
  updateControls();
  const deadline = setTimeout(() => controller.abort(), 12_000);
  const resumeFocus = document.activeElement === retry;

  try {
    const response = await fetch(`./api/history?page=${page}`, {
      method: "GET",
      credentials: "omit",
      mode: "same-origin",
      redirect: "error",
      cache: "no-store",
      headers: { Accept: "application/json" },
      signal: controller.signal,
    });
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const data = validate(await response.json());
    if (request !== pending) return;
    const previousPage = snapshot?.page;
    render(data);
    snapshot = data;
    errorNotice.hidden = true;
    errorMessage.textContent = "";
    if (!quiet && previousPage && previousPage !== data.page) {
      historyTitle.focus({ preventScroll: true });
      window.scrollTo(0, window.scrollY + historyTitle.getBoundingClientRect().top - 12);
    } else if (resumeFocus && document.activeElement === retry) {
      historyTitle.focus();
    }
  } catch {
    if (request !== pending) return;
    retryPage = page;
    const message = snapshot ? "暂时无法更新记录，仍显示上次加载的结果。" : "暂时无法加载检测记录，请重试。";
    if (errorMessage.textContent !== message) errorMessage.textContent = message;
    errorNotice.hidden = false;
    if (!snapshot) historyState.hidden = true;
  } finally {
    clearTimeout(deadline);
    if (request === pending) {
      request = null;
      updateControls();
      queueRefresh();
    }
  }
}

previous.addEventListener("click", () => {
  if (previous.getAttribute("aria-disabled") === "false") loadPage(snapshot.page - 1);
});
next.addEventListener("click", () => {
  if (next.getAttribute("aria-disabled") === "false") loadPage(snapshot.page + 1);
});
retry.addEventListener("click", () => {
  if (retry.getAttribute("aria-disabled") === "false") loadPage(retryPage);
});
document.addEventListener("visibilitychange", queueRefresh);
loadPage(1);
