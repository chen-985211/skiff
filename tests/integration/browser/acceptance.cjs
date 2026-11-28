// Run via the Go fixture so the browser, bridge, queue, engine and downloads are isolated.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { chromium } = require(
  process.env.SKIFF_PLAYWRIGHT_MODULE || "playwright",
);

(async () => {
  const extension = path.resolve(__dirname, "../../../extensions/chromium");
  const context = await chromium.launchPersistentContext(
    process.env.SKIFF_TEST_PROFILE,
    {
      channel: "chromium",
      executablePath: process.env.SKIFF_CHROMIUM_EXECUTABLE || undefined,
      headless: true,
      locale: "en-US",
      args: [
        "--enable-unsafe-extension-debugging",
        `--disable-extensions-except=${extension}`,
        `--load-extension=${extension}`,
      ],
    },
  );
  try {
    const worker =
      context.serviceWorkers()[0] ||
      (await context.waitForEvent("serviceworker", { timeout: 10000 }));
    const source = process.env.SKIFF_TEST_SOURCE;
    const ordinary = context.pages()[0] || (await context.newPage());
    await ordinary.goto(source);
    await ordinary.bringToFront();
    assert.ok(
      await worker.evaluate(() => chrome.action.onClicked.hasListeners()),
      "extension toolbar listener must be registered",
    );
    assert.ok(
      await worker.evaluate(async () => {
        const [active] = await chrome.tabs.query({
          active: true,
          currentWindow: true,
        });
        return active && (await chrome.action.isEnabled(active.id));
      }),
      "extension must be enabled on the active fixture tab",
    );
    const selectedText = await ordinary.locator("#batch").evaluate((el) => {
      const range = document.createRange();
      range.selectNodeContents(el);
      const selection = getSelection();
      selection.setBaseAndExtent(range.endContainer, range.endOffset, range.startContainer, range.startOffset);
      return selection.toString();
    });
    const browserCDP = await context.browser().newBrowserCDPSession();
    const { targetInfos } = await browserCDP.send("Target.getTargets", {
      filter: [{ type: "tab" }],
    });
    const targetInfo =
      targetInfos.find((t) => t.url === ordinary.url()) ||
      (targetInfos.length === 1 && targetInfos[0]);
    assert.ok(targetInfo, "fixture tab must exist");
    const [tab] = await Promise.all([
      context.waitForEvent("page", { timeout: 10000 }),
      browserCDP.send("Extensions.triggerAction", {
        id: new URL(worker.url()).host,
        targetId: targetInfo.targetId,
      }),
    ]);
    assert.equal(await ordinary.evaluate(() => getSelection().toString()), selectedText);
    assert.ok(await ordinary.locator("#batch").evaluate((el) => {
      const selection = getSelection();
      return selection.anchorNode === el && selection.anchorOffset === el.childNodes.length &&
        selection.focusNode === el && selection.focusOffset === 0;
    }), "sending must preserve the original backwards selection");
    await tab.locator("#pairCode").fill(process.env.SKIFF_TEST_PAIRING);
    await tab.locator("#connect").click();
    await tab.locator("#connection[data-connected=true]").waitFor();
    assert.equal(
      await tab.locator("#links").inputValue(),
      ["new.zip", "existing.zip", "retry.zip"]
        .map((s) => source + "/" + s)
        .join("\n"),
    );
    await tab.locator("#headerPanel summary").click();
    await tab.locator("#headers").fill("X-Skiff-Test: batch");
    await tab.locator("#send").click();
    await tab.locator('[data-status="added"]').waitFor();
    await tab.locator('[data-status="failed"]').waitFor();
    await tab.locator('[data-status="duplicate"]').waitFor();
    for (const [name, status] of [
      ["new.zip", "added"],
      ["existing.zip", "duplicate"],
      ["retry.zip", "failed"],
    ]) {
      assert.ok(
        (await tab.locator(`[data-status="${status}"]`).innerText()).includes(
          name,
        ),
      );
    }
    assert.equal(
      await tab.locator("#headers").inputValue(),
      "",
      "new batches must start without credentials from this batch",
    );
    const first = await tab.locator("#summary").innerText();
    const evidence = path.resolve(
      __dirname,
      "../../../test-results/browser-handoff",
    );
    await fs.mkdir(evidence, { recursive: true });
    await tab
      .locator("#results")
      .screenshot({ path: path.join(evidence, "first-send.png") });
    await tab.reload();
    await tab.locator("#retry").click();
    await tab.locator("#formError:not(:empty)").waitFor();
    await tab.locator("#headers").fill("X-Skiff-Test: batch");
    await tab.locator("#retry").click();
    await tab.waitForFunction(
      () => document.querySelectorAll('[data-status="added"]').length === 2,
    );
    assert.equal(await tab.locator('[data-status="duplicate"]').count(), 1);
    assert.equal(await tab.locator('[data-status="failed"]').count(), 0);
    await tab
      .locator("#results")
      .screenshot({ path: path.join(evidence, "after-retry.png") });
    const downloading = ordinary.waitForEvent("download");
    await ordinary.getByText("Browser download").click();
    const download = await downloading;
    assert.equal(download.suggestedFilename(), "browser.zip");
    assert.equal(
      await fs.readFile(await download.path(), "utf8"),
      "fixture /browser.zip",
    );
    console.log(
      await context.browser().version(),
      first,
      "→",
      await tab.locator("#summary").innerText(),
      "; native download:",
      download.suggestedFilename(),
    );
  } finally {
    await context.close();
  }
})().catch((err) => {
  console.error(err.message);
  process.exitCode = 1;
});
