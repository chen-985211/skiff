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
        const range = selection.getRangeAt(0).cloneRange();
        const node = range.commonAncestorContainer;
        const root = node.nodeType === Node.TEXT_NODE ? node.parentElement : node;
        const isVisible = (link) => {
          const options = { visibilityProperty: true };
          if (link.checkVisibility(options)) return true;
          if (getComputedStyle(link).display !== "contents") return false;
          for (const child of link.querySelectorAll("*")) {
            if (range.intersectsNode(child) && child.checkVisibility(options)) return true;
          }
          if (getComputedStyle(link).visibility !== "visible") return false;
          for (const child of link.childNodes) {
            if (child.nodeType !== Node.TEXT_NODE || !range.intersectsNode(child)) continue;
            const text = document.createRange();
            text.selectNodeContents(child);
            if (text.getClientRects().length) return true;
          }
          return false;
        };
        const enclosing = root.closest?.("a[href]");
        if (enclosing) {
          return isVisible(enclosing) && /^https?:\/\//i.test(enclosing.href)
            ? [enclosing.href]
            : [];
        }
        const plainUrls = (text) => text.split(/\s+/).filter((url) => /^https?:\/\//i.test(url));
        const links = [...root.querySelectorAll("a[href]")].filter(
          (link) => range.intersectsNode(link) && isVisible(link),
        );
        if (!links.length) return plainUrls(selection.toString());

        // Read rendered text between links. Selection supplies the same visible
        // text and block separators that copying the selection would produce.
        const { anchorNode, anchorOffset, focusNode, focusOffset } = selection;
        const rest = range.cloneRange();
        const urls = [];
        const readText = (part) => {
          if (part.collapsed) return;
          selection.setBaseAndExtent(part.startContainer, part.startOffset, part.endContainer, part.endOffset);
          for (const url of plainUrls(selection.toString())) urls.push(url);
        };
        try {
          for (const link of links) {
            const bounds = document.createRange();
            bounds.selectNode(link);
            if (rest.comparePoint(bounds.startContainer, bounds.startOffset) >= 0) {
              const before = rest.cloneRange();
              before.setEndBefore(link);
              readText(before);
            }
            if (/^https?:\/\//i.test(link.href)) urls.push(link.href);
            if (rest.comparePoint(bounds.endContainer, bounds.endOffset) > 0) return urls;
            rest.setStartAfter(link);
          }
          readText(rest);
          return urls;
        } finally {
          selection.setBaseAndExtent(anchorNode, anchorOffset, focusNode, focusOffset);
        }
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
