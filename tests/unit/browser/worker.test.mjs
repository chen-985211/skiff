import { test } from "node:test";
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import vm from "node:vm";

const root = new URL("../../../extensions/chromium/", import.meta.url);

test("right-click sends the chosen link and selection through explicit menu actions", async () => {
  const manifest = JSON.parse(
    await readFile(new URL("manifest.json", root), "utf8"),
  );
  assert.deepEqual([...manifest.permissions].sort(), [
    "activeTab",
    "contextMenus",
    "scripting",
    "storage",
  ]);
  assert.deepEqual(manifest.host_permissions, ["http://127.0.0.1/*"]);
  assert.equal(manifest.content_scripts, undefined);
  const handlers = {},
    menus = [],
    sheets = [],
    tabs = [];
  const event = (name) => ({
    addListener: (fn) => {
      handlers[name] = fn;
    },
  });
  const chrome = {
    i18n: { getMessage: (key) => key },
    runtime: {
      onInstalled: event("install"),
      getURL: (path) => "chrome-extension://fixture/" + path,
    },
    contextMenus: {
      onClicked: event("menu"),
      removeAll: (done) => done(),
      create: (menu) => menus.push(menu.id),
    },
    action: { onClicked: event("action") },
    storage: {
      session: { set: async (values) => sheets.push(...Object.values(values)) },
    },
    tabs: { create: async (tab) => tabs.push(tab) },
    scripting: {
      executeScript: async () => [
        { result: ["https://files.test/b", "https://files.test/c"] },
      ],
    },
  };
  vm.runInNewContext(
    await readFile(new URL(manifest.background.service_worker, root), "utf8"),
    { chrome, crypto, URL },
  );
  handlers.install();
  assert.deepEqual(menus, ["link", "selection"]);
  await handlers.menu(
    {
      menuItemId: "link",
      linkUrl: "https://files.test/a",
      pageUrl: "https://files.test/private?token=example",
    },
    { id: 1 },
  );
  await handlers.menu(
    { menuItemId: "selection", pageUrl: "https://files.test/course" },
    { id: 1 },
  );
  assert.deepEqual(Array.from(sheets[0].urls), ["https://files.test/a"]);
  assert.equal(sheets[0].referer, "https://files.test/");
  assert.deepEqual(Array.from(sheets[1].urls), [
    "https://files.test/b",
    "https://files.test/c",
  ]);
  assert.ok(sheets.every((sheet) => sheet.autoSend));
  assert.equal(tabs.length, 2);
});
