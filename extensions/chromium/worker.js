const message = chrome.i18n.getMessage;

chrome.runtime.onInstalled.addListener(() => {
  chrome.contextMenus.removeAll(() => {
    chrome.contextMenus.create({
      id: "link",
      title: message("sendLink"),
      contexts: ["link"],
      targetUrlPatterns: ["http://*/*", "https://*/*"],
    });
    chrome.contextMenus.create({
      id: "selection",
      title: message("sendSelection"),
      contexts: ["selection"],
      documentUrlPatterns: ["http://*/*", "https://*/*"],
    });
  });
});

async function selectedLinks(tab, frameId, plainText = "") {
  try {
    const [{ result }] = await chrome.scripting.executeScript({
      target: { tabId: tab.id, frameIds: [frameId || 0] },
      func: () => {
        const selection = window.getSelection();
        if (!selection?.rangeCount || selection.isCollapsed) return [];
        const range = selection.getRangeAt(0);
        const links = [...document.querySelectorAll("a[href]")]
          .filter((a) => range.intersectsNode(a))
          .map((a) => a.href)
          .filter((url) => /^https?:\/\//i.test(url));
        return links.length
          ? links
          : selection
              .toString()
              .split(/\s+/)
              .filter((url) => /^https?:\/\//i.test(url));
      },
    });
    return result;
  } catch {
    return plainText.split(/\s+/).filter((url) => /^https?:\/\//i.test(url));
  }
}

async function openSheet(urls, page, autoSend) {
  const key = crypto.randomUUID();
  let referer = "";
  try {
    referer = new URL(page).origin + "/";
  } catch {
    /* No HTTP document. */
  }
  await chrome.storage.session.set({ [key]: { urls, referer, autoSend } });
  try {
    await chrome.tabs.create({
      url: chrome.runtime.getURL("send.html#" + key),
    });
  } catch (error) {
    await chrome.storage.session.remove(key);
    throw error;
  }
}

chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  const urls =
    info.menuItemId === "link"
      ? [info.linkUrl]
      : await selectedLinks(tab, info.frameId, info.selectionText);
  await openSheet(urls, info.frameUrl || info.pageUrl, true);
});
chrome.action.onClicked.addListener(async (tab) => {
  await openSheet(await selectedLinks(tab, 0), tab.url, false);
});
