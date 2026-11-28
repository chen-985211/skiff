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
        const node = range.commonAncestorContainer;
        const parent =
          node.nodeType === Node.ELEMENT_NODE ? node : node.parentElement;
        const enclosingLink = parent?.closest("a[href]");
        if (enclosingLink) {
          return /^https?:\/\//i.test(enclosingLink.href)
            ? [enclosingLink.href]
            : [];
        }
        const selected = range.cloneContents();
        for (const link of selected.querySelectorAll("a[href]")) {
          link.replaceWith(/^https?:\/\//i.test(link.href) ? " " + link.href + " " : " ");
        }
        // textContent joins adjacent blocks, including the text on either side of a line break.
        const blocks = "br,p,div,li,td,th,pre,h1,h2,h3,h4,h5,h6,section,article,blockquote";
        for (const block of selected.querySelectorAll(blocks)) {
          block.before(" ");
          block.after(" ");
        }
        return selected.textContent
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
