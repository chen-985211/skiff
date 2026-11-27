import { sendRows } from "./batch.mjs";
import { newID, pairing, verify, submit } from "./connection.mjs";

const $ = (id) => document.getElementById(id);
const msg = chrome.i18n.getMessage;
document.documentElement.lang = chrome.i18n.getUILanguage();
document.title = msg("appName");
for (const el of document.querySelectorAll("[data-msg]"))
  el.textContent = msg(el.dataset.msg);
for (const el of document.querySelectorAll("[data-label]"))
  el.setAttribute("aria-label", msg(el.dataset.label));
for (const el of document.querySelectorAll("[data-placeholder]"))
  el.placeholder = msg(el.dataset.placeholder);

const reasons = {
  OFFLINE: "offline",
  PAIRING: "pairingError",
  UNCONFIRMED: "unconfirmed",
  LINKS_REQUIRED: "badURL",
  INVALID_HEADERS: "badHeaders",
  MANAGED_HEADER: "badHeaders",
  MIXED_HEADER_ORIGINS: "badHeaders",
  RESTORE_HEADERS: "restoreHeaders",
  DOWNLOAD_DIRECTORY_UNAVAILABLE: "badDirectory",
  INSUFFICIENT_DISK_SPACE: "diskFull",
  ENGINE_START_FAILED: "engineError",
  ENGINE_CONNECTION_FAILED: "engineError",
};
function reason(code) {
  return reasons[code]
    ? msg(reasons[code])
    : msg("desktopError") + (code ? " · " + code : "");
}
function origin(url) {
  try {
    const u = new URL(url);
    return ["http:", "https:"].includes(u.protocol) ? u.origin : "";
  } catch {
    return "";
  }
}
function title(url) {
  try {
    const parsed = new URL(url);
    return decodeURIComponent(parsed.pathname.split("/").pop()) || parsed.host;
  } catch {
    return url;
  }
}
function element(tag, value, className) {
  const el = document.createElement(tag);
  el.textContent = value;
  if (className) el.className = className;
  return el;
}

let connection = (await chrome.storage.local.get("connection")).connection;
let busy = false;
let rows = JSON.parse(sessionStorage.getItem("rows") || "[]");
let referer = sessionStorage.getItem("referer") || "";
let autoSend = false;
let retryHeaders = "";
for (const row of rows) {
  if (row.status === "pending")
    Object.assign(row, { status: "failed", code: "UNCONFIRMED" });
}
$("links").value = sessionStorage.getItem("draft") || "";
const launchKey = location.hash.slice(1);
if (launchKey) {
  const launch = (await chrome.storage.session.get(launchKey))[launchKey];
  if (launch) {
    $("links").value = launch.urls.join("\n");
    referer = launch.referer;
    autoSend = launch.autoSend && launch.urls.length > 0;
    sessionStorage.setItem("referer", referer);
    sessionStorage.setItem("draft", $("links").value);
    await chrome.storage.session.remove(launchKey);
  }
  history.replaceState(null, "", location.pathname);
}

function showConnection() {
  $("connection").textContent = msg(connection ? "connected" : "unpaired");
  $("connection").dataset.connected = String(Boolean(connection));
  $("pairPanel").open = !connection;
}
function render() {
  sessionStorage.setItem("rows", JSON.stringify(rows));
  const counts = { added: 0, duplicate: 0, failed: 0, pending: 0 };
  const list = document.createDocumentFragment();
  for (const row of rows) {
    counts[row.status]++;
    const li = document.createElement("li");
    li.dataset.status = row.status;
    li.append(
      element("strong", title(row.url)),
      element("span", msg(row.status), "state"),
      element("small", row.url),
    );
    if (row.status === "failed") {
      li.append(element("span", reason(row.code), "reason"));
      if (row.code === "LINKS_REQUIRED" && !busy) {
        const input = document.createElement("input");
        input.type = "text";
        input.value = row.url;
        input.dataset.edit = row.id;
        input.setAttribute("aria-label", msg("editURL"));
        li.append(input);
      }
    }
    list.append(li);
  }
  $("rows").replaceChildren(list);
  $("results").hidden = !rows.length;
  $("summary").textContent = Object.entries(counts)
    .filter(([key, n]) => key !== "pending" || n > 0)
    .map(([key, n]) => msg(key) + " " + n)
    .join(" · ");
  $("retry").hidden = counts.failed === 0;
  $("retry").disabled = busy;
  $("send").disabled = busy || !$("links").value.trim();
  $("headers").disabled = busy;
}

async function send(retrying) {
  if (busy) return;
  $("formError").textContent = "";
  const requested = retrying
    ? rows.filter((row) => row.status === "failed")
    : $("links")
        .value.split(/\r?\n/)
        .map((s) => s.trim())
        .filter(Boolean)
        .map((url) => ({ id: newID(), url, referer }));
  if (!requested.length) return;
  if (retrying) {
    for (const input of $("rows").querySelectorAll("[data-edit]")) {
      const row = requested.find((r) => r.id === input.dataset.edit);
      if (row && input.value.trim() !== row.url) {
        row.id = newID();
        row.url = input.value.trim();
      }
    }
  }
  const headers = $("headers").value.trim() || (retrying ? retryHeaders : "");
  if (headers) {
    const origins = new Set(requested.map((row) => origin(row.url)));
    if (
      origins.size !== 1 ||
      origins.has("") ||
      requested.some(
        (row) => row.headerOrigin && row.headerOrigin !== origin(row.url),
      )
    ) {
      $("formError").textContent = msg("badHeaders");
      return;
    }
    for (const row of requested) row.headerOrigin = origin(row.url);
  } else if (requested.some((row) => row.headerOrigin)) {
    $("headerPanel").open = true;
    $("formError").textContent = msg("restoreHeaders");
    return;
  }
  // Headers live only in this page's memory and belong to the current receipt.
  retryHeaders = headers;
  $("headers").value = "";
  $("headerPanel").open = false;
  if (!retrying) {
    rows = requested;
    $("links").value = "";
    sessionStorage.removeItem("draft");
  }
  for (const row of requested) row.status = "pending";
  busy = true;
  render();
  try {
    const destination = (await chrome.storage.local.get("connection"))
      .connection;
    await verify(destination);
    await sendRows(rows, (row) => submit(destination, row, headers), render);
  } catch (error) {
    const code = reasons[error.message] ? error.message : "UNCONFIRMED";
    for (const row of requested)
      if (row.status === "pending")
        Object.assign(row, { status: "failed", code });
    if (code === "PAIRING") $("pairPanel").open = true;
  } finally {
    busy = false;
    render();
  }
}

$("links").oninput = () => {
  sessionStorage.setItem("draft", $("links").value);
  $("send").disabled = busy || !$("links").value.trim();
};
$("pairForm").onsubmit = async (event) => {
  event.preventDefault();
  $("connect").disabled = true;
  $("pairError").textContent = "";
  try {
    const candidate = pairing($("pairCode").value);
    await verify(candidate);
    await chrome.storage.local.set({ connection: candidate });
    connection = candidate;
    $("pairCode").value = "";
    showConnection();
    if (autoSend) {
      autoSend = false;
      await send(false);
    }
  } catch (error) {
    $("pairError").textContent = reason(
      reasons[error.message] ? error.message : "PAIRING",
    );
  } finally {
    $("connect").disabled = false;
  }
};
$("compose").onsubmit = (event) => {
  event.preventDefault();
  autoSend = false;
  void send(false);
};
$("retry").onclick = () => send(true);
showConnection();
render();
if (autoSend && connection) {
  autoSend = false;
  await send(false);
}
