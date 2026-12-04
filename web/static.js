"use strict";

(() => {
  let startup;

  async function boot() {
    const encoded = document.querySelector("#iqtest-wasm").content.textContent.trim();
    const binary = atob(encoded);
    const compressed = new Uint8Array(binary.length);
    for (let i = 0; i < binary.length; i++) compressed[i] = binary.charCodeAt(i);
    const decompressed = new Blob([compressed]).stream().pipeThrough(new DecompressionStream("gzip"));
    const go = new Go();
    const wasm = await WebAssembly.instantiate(await new Response(decompressed).arrayBuffer(), go.importObject);
    return new Promise((resolve, reject) => {
      globalThis.iqtestRegister = (config, maxSize, challenge, score) => {
        delete globalThis.iqtestRegister;
        resolve({ config: JSON.parse(config), maxSize, challenge, score });
      };
      go.run(wasm.instance).then(() => {
        delete globalThis.iqtestRegister;
        reject(new Error("ModelTrace stopped"));
      }, reject);
    });
  }

  async function ready() {
    startup ??= boot().catch((error) => {
      startup = undefined;
      throw error;
    });
    return startup;
  }

  async function responseBytes(response, maxSize) {
    const reader = response.body.getReader();
    const chunks = [];
    let size = 0;
    let finished = false;
    try {
      while (true) {
        const { value, done } = await reader.read();
        if (done) { finished = true; break; }
        size += value.byteLength;
        if (size > maxSize) return null;
        chunks.push(value);
      }
    } finally {
      if (!finished) reader.cancel().catch(() => {});
      reader.releaseLock();
    }
    const joined = new Uint8Array(size);
    let offset = 0;
    for (const chunk of chunks) {
      joined.set(chunk, offset);
      offset += chunk.byteLength;
    }
    return joined;
  }

  async function checkOne(engine, key, model) {
    const start = performance.now();
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), 120_000);
    const result = { model, status: "error" };
    try {
      const challenge = JSON.parse(engine.challenge(model));
      if (!challenge) {
        result.error = "生成检测题失败，请重试。";
        return result;
      }
      result.expected_count = challenge.expected;
      const response = await fetch("/v1/responses", {
        method: "POST",
        credentials: "omit",
        mode: "same-origin",
        redirect: "error",
        cache: "no-store",
        signal: controller.signal,
        headers: {
          "Authorization": `Bearer ${key}`,
          "Content-Type": "application/json",
          "Accept": "text/event-stream, application/json",
        },
        body: JSON.stringify(challenge.request),
      });
      const body = response.status === 200 ? await responseBytes(response, engine.maxSize) : new Uint8Array();
      if (response.status !== 200) response.body?.cancel().catch(() => {});
      if (!body) {
        result.error = "Sub2API 响应超过检测大小限制。";
        return result;
      }
      Object.assign(result, JSON.parse(engine.score(model, challenge.expected, response.status, response.headers.get("Content-Type") ?? "", body)));
    } catch {
      result.error = controller.signal.aborted ? "Sub2API 响应超时，请稍后重试。" : "读取 Sub2API 响应失败，请检查网关状态。";
    } finally {
      clearTimeout(timer);
      result.elapsed_ms = Math.round(performance.now() - start);
    }
    return result;
  }

  globalThis.iqtestStatic = {
    async config() {
      try {
        return new Response(JSON.stringify((await ready()).config));
      } catch {
        return new Response(JSON.stringify({ error: "无法启动检测引擎，请使用新版浏览器，并联系管理员检查该页面的安全策略。" }), { status: 503 });
      }
    },
    async check(key, models) {
      const engine = await ready();
      const results = await Promise.all(models.map((model) => checkOne(engine, key, model)));
      return new Response(JSON.stringify({ results }));
    },
  };
})();
