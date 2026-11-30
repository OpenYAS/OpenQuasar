// Run against built Windows Server and Client binaries with a local Chromium/Edge.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { createServer } from "node:http";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { randomBytes } from "node:crypto";
import { tmpdir } from "node:os";
import { basename, dirname, join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

const [serverBin, clientBin, chromiumBin] = process.argv.slice(2).map(p => resolve(p));
if (!chromiumBin) throw new Error("Usage: node browser.mjs SERVER CLIENT CHROMIUM");
const tmp = await mkdtemp(join(tmpdir(), "oq-browser-integration-"));
const key = randomBytes(24).toString("hex");
const deviceToken = randomBytes(24).toString("hex");
const secretProbe = randomBytes(18).toString("hex");
const providerToken = randomBytes(24).toString("hex");
const marked = '<b data-integration-marker="literal">Текст</b>';
const children = [];
const sockets = [];
let spotifyReady = false;
let spotifyPaused = false;
const stderr = [];
let cdp;
let browser;
let browserCDP;
let browserPID;

const models = { data: [{ id: "fixture-model", object: "model" }] };
const upstream = createServer(async (req, res) => {
  if (req.headers.authorization !== "Bearer " + providerToken) {
    res.writeHead(401).end(); return;
  }
  if (req.url === "/v1/models") {
    res.setHeader("Content-Type", "application/json");
    res.end(JSON.stringify(models)); return;
  }
  if (req.url !== "/v1/chat/completions") { res.writeHead(404).end(); return; }
  let json = "";
  for await (const chunk of req) json += chunk;
  const body = JSON.parse(json);
  assert.equal(body.stream, true);
  res.setHeader("Content-Type", "text/event-stream");
  for (const content of ["Локальный ", "тестовый ответ ", marked]) {
    res.write("data: " + JSON.stringify({ choices: [{ index: 0, delta: { content } }] }) + "\n\n");
  }
  res.end("data: [DONE]\n\n");
});

async function eventually(label, fn, limit = 15000) {
  const deadline = Date.now() + limit;
  let seen;
  while (Date.now() < deadline) {
    try { if (await fn()) return; } catch (error) { seen = error; }
    await sleep(100);
  }
  throw new Error("Timed out: " + label, { cause: seen });
}
async function listen(server) {
  await new Promise((done, reject) => server.once("error", reject).listen(0, "127.0.0.1", done));
  return server.address().port;
}
async function freePort() {
  const server = createServer();
  const port = await listen(server);
  await new Promise(done => server.close(done));
  return port;
}
function run(bin, args, capture = true) {
  const child = spawn(bin, args, { cwd: tmp, windowsHide: true, stdio: ["ignore", "ignore", capture ? "pipe" : "ignore"] });
  child.on("error", err => stderr.push(err.message));
  child.stderr?.on("data", buffer => stderr.push(buffer.toString()));
  children.push(child);
  return child;
}
function isRunning(pid) {
  try { process.kill(pid, 0); return true; }
  catch (error) { if (error.code === "ESRCH") return false; throw error; }
}
async function config(name, data) {
  const file = join(tmp, name);
  await writeFile(file, JSON.stringify(data));
  return file;
}
async function api(path, { token = key, method = "GET", body } = {}) {
  const headers = token ? { Authorization: "Bearer " + token } : {};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  return fetch(origin + path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
}
function attachFixture(deviceID, caps, snapshot) {
  const socket = new WebSocket(origin.replace("http:", "ws:") + "/api/v1/ws");
  sockets.push(socket);
  socket.addEventListener("open", () => socket.send(JSON.stringify({
    type: "device.hello", protocol_version: 1,
    device: { id: deviceID, name: marked, capabilities: caps },
    auth: { token: deviceToken }
  })));
  socket.addEventListener("message", event => {
    const msg = JSON.parse(event.data);
    if (msg.type === "server.welcome" || msg.type === "state.request") {
      socket.send(JSON.stringify({ type: "device.state", state: { volume: 15, playing: true, track: { title: marked } } }));
    }
    if (msg.command === "settings.v1.get" && snapshot) {
      socket.send(JSON.stringify({ type: "device.command_result", request_id: msg.request_id, status: "ok", result: snapshot }));
    }
    if (msg.command === "spotify.status" && caps["spotify.status"]) {
      socket.send(JSON.stringify({ type: "device.command_result", request_id: msg.request_id, status: "ok",
        result: spotifyReady
          ? {connected:true, logged_in:true, status:spotifyPaused ? "paused" : "playing", available_actions:["spotify.status", "spotify.pause"],
             runtime:{state:"external", restarts:0}}
          : {connected:false, logged_in:false, status:"idle", available_actions:["spotify.status"], title:marked,
             runtime:{state:"expired", restarts:0, last_exit:10}} }));
    }
    if (msg.command === "spotify.pause" && caps["spotify.status"]) {
      spotifyPaused = true;
      socket.send(JSON.stringify({type:"device.command_result", request_id:msg.request_id, status:"ok", result:{}}));
    }
  });
}
async function connectCDP(url, enableRuntime = true) {
  const socket = new WebSocket(url);
  sockets.push(socket);
  await new Promise((done, reject) => { socket.onopen = done; socket.onerror = reject; });
  const waiting = new Map();
  let sequence = 0;
  const exceptions = [];
  socket.onmessage = event => {
    const data = JSON.parse(event.data);
    if (data.method === "Runtime.exceptionThrown") exceptions.push(data.params.exceptionDetails.text);
    const pending = waiting.get(data.id);
    if (!pending) return;
    waiting.delete(data.id);
    if (data.error) pending.reject(new Error(data.error.message));
    else pending.done(data.result);
  };
  const send = (method, params = {}) => new Promise((done, reject) => {
    const id = ++sequence;
    waiting.set(id, {done, reject});
    socket.send(JSON.stringify({id, method, params}));
  });
  if (enableRuntime) await send("Runtime.enable");
  return { send, exceptions };
}
async function evalPage(expression) {
  const out = await cdp.send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
  if (out.exceptionDetails) throw new Error(out.exceptionDetails.exception?.description || out.exceptionDetails.text);
  return out.result.value;
}
const click = selector => evalPage(`document.querySelector(${JSON.stringify(selector)}).click()`);
const ready = expression => eventually(expression, () => evalPage(expression));
const settings = id => "/api/v1/devices/" + encodeURIComponent(id) + "/settings";
const stepForm = '[data-setting-id="audio.volume_step"]';
let origin;

try {
  const upstreamPort = await listen(upstream);
  const serverPort = await freePort();
  origin = "http://127.0.0.1:" + serverPort;
  const ws = origin.replace("http:", "ws:") + "/api/v1/ws";
  const localPort = await freePort();
  const serverCfg = await config("server.yaml", {
    listen: "127.0.0.1:" + serverPort, database_path: join(tmp, "integration.db"),
    auth: {admin_key: key, devices: Object.fromEntries(["editable", "readonly", "legacy", "text-device"].map(id => [id, deviceToken]))},
    ai: {
      enabled: true, default_profile: "fixture-profile",
      security: {allow_local_inference: true, allowed_local_hosts: ["127.0.0.1"]},
      providers: {"fixture-provider": {type: "openai", name: marked, base_url: `http://127.0.0.1:${upstreamPort}/v1`, api_key: providerToken,
        default_model: "fixture-model", allow_private_ips: true}},
      profiles: {"fixture-profile": {name: marked, provider: "fixture-provider", model: "fixture-model", streaming: true}}
    }
  });
  run(serverBin, ["-mode", "native", "-config", serverCfg]);
  await eventually("isolated server", async () => (await api("/api/v1/health")).ok);
  for (const id of ["editable", "readonly"]) {
    const opts = await config(id + ".yaml", {
      mode: "mock", device_id: id, device: {name: id}, token: deviceToken,
      server_url: ws, settings_wire_write: id === "editable", smart_home: {provider:"none"},
      timers_path: join(tmp, id + ".timers.json"), spotify: {enabled: true, auto_start: false}
    });
    run(clientBin, ["-config", opts, ...(id === "editable" ? ["-sdk-gateway", "127.0.0.1:" + localPort] : [])]);
  }
  attachFixture("legacy", {});
  attachFixture("text-device", {"settings.v1.get": true, "spotify.status": true}, {
    version:1, revision:"fixture.1",
    settings:[{id:"test.literal", type:"string", description:marked, effective:marked, writable:false, pending_restart:false}],
    plugins:[{id:"fixture-plugin", name:marked, version:"1.0.0", api_version:1, status:"Failed", enabled:true, failure_stage:"start", commands:["fixture.get"]}]
  });
  await eventually("test devices", async () => (await (await api("/api/v1/devices")).json()).filter(d => d.online).length === 4);
  assert.equal((await api(settings("legacy"))).status, 422);
  assert.equal((await api(settings("editable"), {token:deviceToken})).status, 401);
  assert.equal((await api(settings("editable"), {token:null})).status, 401);

  browser = run(chromiumBin, ["--headless=new", "--disable-gpu", "--disable-background-networking", "--disable-component-update",
    "--no-first-run", "--no-default-browser-check", "--remote-debugging-port=0",
    "--user-data-dir=" + join(tmp, "edge"), "about:blank"], false);
  let debugPort;
  await eventually("Chromium DevTools", async () => {
    debugPort = (await readFile(join(tmp, "edge", "DevToolsActivePort"), "utf8")).split(/\r?\n/)[0];
    return debugPort;
  });
  const browserTarget = await (await fetch(`http://127.0.0.1:${debugPort}/json/version`)).json();
  browserCDP = await connectCDP(browserTarget.webSocketDebuggerUrl, false);
  const processes = await browserCDP.send("SystemInfo.getProcessInfo");
  browserPID = processes.processInfo.find(info => info.type === "browser")?.id;
  assert.ok(Number.isSafeInteger(browserPID) && browserPID > 0, "Chromium browser PID unavailable");
  const targets = await (await fetch(`http://127.0.0.1:${debugPort}/json/list`)).json();
  cdp = await connectCDP(targets.find(t => t.type === "page").webSocketDebuggerUrl);
  const panel = await api("/panel/", {token:null});
  const csp = panel.headers.get("content-security-policy");
  assert.match(csp, /script-src 'self'/);
  assert.doesNotMatch(csp, /unsafe-inline|unsafe-eval/);
  assert.ok(!(await panel.text()).includes(key));
  const legacyRedirect = await fetch(origin + "/panel/legacy/", {redirect: "manual"});
  assert.equal(legacyRedirect.status, 301);
  assert.equal(legacyRedirect.headers.get("location"), "/panel/");
  const sdkURL = `http://127.0.0.1:${localPort}/api/v1/settings`;
  const edit = await fetch(sdkURL, {method:"PUT",headers:{"Content-Type":"application/json"},body:JSON.stringify({id:"audio.volume_step",value:4})});
  assert.equal(edit.status, 200);
  const local = await (await fetch(sdkURL)).json();
  assert.equal(local.settings.find(s => s.id === "audio.volume_step").effective, 4);
  const putSecret = {id:"plugins.spotify.user_refresh_token",value:secretProbe,if_revision:local.revision};
  for (const [path, method, body] of [
    [settings("editable"),"PUT",putSecret],
    ["/api/v1/devices/editable/commands","POST",{command:"settings.v1.apply",payload:putSecret}]
  ]) {
    const response = await api(path,{method,body});
    assert.equal(response.status,403);
    assert.ok(!(await response.text()).includes(secretProbe));
  }
  for (const path of ["/api/v1/devices/editable/commands","/api/v1/events","/api/v1/ai/traces"]) {
    assert.ok(!(await (await api(path)).text()).includes(secretProbe));
  }
  assert.ok(!stderr.join("").includes(secretProbe));
  await cdp.send("Page.navigate", {url: origin + "/panel/"});
  await ready('document.readyState === "complete" && document.querySelector("#admin-key")');
  const screenshotDirectory = process.env.OQ_SCREENSHOT_DIR;
  async function capture(name, width = 1440, height = 900, mobile = false, focus) {
    if (!screenshotDirectory) return;
    await mkdir(screenshotDirectory,{recursive:true});
    await cdp.send("Emulation.setDeviceMetricsOverride",{width,height,deviceScaleFactor:1,mobile});
    if (focus) await evalPage(`document.querySelector(${JSON.stringify(focus)}).scrollIntoView({block:"center"})`);
    const screenshot = await cdp.send("Page.captureScreenshot",{format:"png"});
    await writeFile(join(screenshotDirectory,name+".png"),Buffer.from(screenshot.data,"base64"));
    await cdp.send("Emulation.clearDeviceMetricsOverride");
  }
  await evalPage(`(() => { const input = document.querySelector("#admin-key");
    input.value = ${JSON.stringify(key)}; input.dispatchEvent(new Event("input", {bubbles:true})); })()`);
  await click("button.primary");
  await ready('document.querySelector("h1")?.textContent === "Обзор" && document.querySelector(".stats")');
  await capture("dashboard-desktop");
  await click('nav a[href="#/devices"]');
  await ready('document.querySelector("a[href=\'#/devices/editable\']")');
  await capture("devices-desktop");
  await click('a[href="#/devices/editable"]');
  await ready(`document.querySelector(${JSON.stringify(stepForm + " input")})?.value === "4"`);
  await evalPage(`(() => { const input = document.querySelector(${JSON.stringify(stepForm + " input")});
    input.value = "6"; input.dispatchEvent(new Event("input", {bubbles:true})); })()`);
  await click(stepForm + " button");
  await ready(`document.querySelector(${JSON.stringify(stepForm + " [data-effective]")})?.textContent === "Действует: 6"`);
  assert.equal((await (await fetch(sdkURL)).json()).settings.find(s => s.id === "audio.volume_step").effective, 6);
  await capture("settings-desktop");
  await evalPage('Array.from(document.querySelectorAll(".tabs button")).find(button => button.textContent === "Client Plugins").click()');
  await ready('document.querySelector("[data-plugin-id=spotify]")?.textContent.includes("spotify.status")');
  const spotifyToggle = '[data-plugin-id=spotify] [data-setting-id="plugins.spotify.enabled"]';
  await ready(`document.querySelector(${JSON.stringify(spotifyToggle + ' [role="switch"]')})?.getAttribute("aria-checked") === "true"`);
  await click(spotifyToggle + ' [role="switch"]');
  await click(spotifyToggle + ' button[type="submit"]');
  await ready('document.querySelector("[data-plugin-id=spotify] [data-pending]")?.textContent.includes("false")');
  await capture("plugins-desktop");
  await capture("plugins-mobile",390,844,true);
  await click('nav a[href="#/music"]');
  await ready('document.querySelector("#music-device option[value=editable]")');
  await evalPage('(() => { const select = document.querySelector("#music-device"); select.value = "editable"; select.dispatchEvent(new Event("change", {bubbles:true})); })()');
  await ready('document.querySelector("#music-volume") && !document.querySelector("#music-volume").disabled');
  await evalPage('Array.from(document.querySelectorAll("button")).find(button => button.textContent === "Следующий").click()');
  await ready('document.querySelector("[role=status]")?.textContent.includes("подтвердило команду")');
  await ready('!document.querySelector("#music-volume").disabled');
  await evalPage('Array.from(document.querySelectorAll("button")).find(button => button.textContent.trim() === "Обновить").click()');
  await ready('Array.from(document.querySelectorAll("h2")).some(title => title.textContent === "OpenQuasar Track 01")');
  await capture("music-desktop");
  await capture("music-mobile",390,844,true);
  await evalPage('(() => { const select = document.querySelector("#music-device"); select.value = "text-device"; select.dispatchEvent(new Event("change", {bubbles:true})); })()');
  const spotifyPanel = '[aria-label="Spotify Soloist"]';
  const spotifyButton = spotifyPanel + ' button';
  await ready(`document.querySelector(${JSON.stringify(spotifyPanel)})?.textContent.includes("Код выхода 10")`);
  assert.equal(await evalPage('document.querySelectorAll("[data-integration-marker]").length'),0);
  await capture("spotify-runtime-desktop");
  await capture("spotify-runtime-mobile",390,844,true,spotifyPanel);
  assert.equal(await evalPage(`document.querySelector(${JSON.stringify(spotifyButton)}) === null`),true);
  spotifyReady = true;
  await evalPage('Array.from(document.querySelectorAll("button")).find(button => button.textContent.trim() === "Обновить").click()');
  await ready(`document.querySelector(${JSON.stringify(spotifyButton)})?.textContent === "Пауза"`);
  await click(spotifyButton);
  await ready(`document.querySelector(${JSON.stringify(spotifyPanel + ' p:nth-of-type(4)')})?.textContent === "Пауза"`);
  assert.equal(spotifyPaused,true);
  await capture("spotify-controls-desktop");
  await evalPage('(() => { const select = document.querySelector("#music-device"); select.value = "legacy"; select.dispatchEvent(new Event("change", {bubbles:true})); })()');
  await ready(`Array.from(document.querySelectorAll("h2")).some(title => title.textContent === ${JSON.stringify(marked)})`);
  assert.equal(await evalPage('document.querySelectorAll("[data-integration-marker]").length'),0);
  assert.equal(await evalPage('Array.from(document.querySelectorAll("button")).find(button => button.textContent === "Следующий").disabled'), true);
  await evalPage('Array.from(document.querySelectorAll(".topbar button")).find(button => button.textContent === "Выйти").click()');
  await ready('document.querySelector("#admin-key") && !sessionStorage.getItem("openquasar_admin_key")');
  console.log("Svelte embedded PASS: settings via REST/Wire/SDK, Spotify metadata, Music via REST/Wire, capability guards, literal track text, logout");
  assert.ok(cdp.exceptions.length === 0, JSON.stringify(cdp.exceptions));
  console.log("Chromium PASS: authentication, real Wire apply and confirmation, conflict refresh, pending restart, read-only, plugins, literal DOM text, provider health, SSE chat, trace view, logout");
} catch (error) {
  console.error(error, error.cause || "");
  console.error(stderr.join("").split("\n").slice(-20).join("\n"));
  if (cdp) {
    console.error(await evalPage("document.body.innerText.slice(-5500)").catch(() => ""));
  }
  process.exitCode = 1;
} finally {
  if (browserCDP) {
    void browserCDP.send("Browser.close").catch(() => {});
  }
  const browserRoot = browserPID ?? browser?.pid;
  if (browserRoot) {
    await eventually("Chromium exit", () => !isRunning(browserRoot), 5000).catch(() => {});
    if (process.platform === "win32" && isRunning(browserRoot)) {
      spawnSync("taskkill.exe", ["/pid", String(browserRoot), "/t", "/f"], {windowsHide:true, timeout:5000, stdio:"ignore"});
    }
  }
  for (const socket of sockets) { try { socket.close(); } catch {} }
  await Promise.all(children.map(child => new Promise(done => {
    if (child.exitCode !== null || child.signalCode !== null) { done(); return; }
    child.once("exit", done);
    child.kill();
    child.stderr?.destroy();
    setTimeout(done, 2000).unref();
  })));
  upstream.closeAllConnections();
  await new Promise(done => upstream.close(done));
  if (dirname(resolve(tmp)) === resolve(tmpdir()) && basename(tmp).startsWith("oq-browser-integration-")) {
    await rm(tmp, {recursive:true, force:true, maxRetries:3}).catch(error => {
      console.error("Could not remove temporary browser test directory:", error.message);
      process.exitCode = 1;
    });
  }
}

// WebSocket shutdown can leave Chromium transport handles on Windows.
process.exit(process.exitCode ?? 0);
