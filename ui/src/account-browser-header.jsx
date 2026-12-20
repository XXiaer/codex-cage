import React, { useCallback, useEffect, useRef, useState } from "react";
import { normalizeURL } from "./api";
import { runtimeSocketURL } from "./client-context.mjs";
import { useTranslation } from "./interface-language.mjs";
import { Modal } from "./modal";
import { BrowserHeader } from "./pane-headers";
import { orderedTabs, tabName } from "./workspace-state.mjs";
import { isHistoryShortcut } from "./workbench-shortcuts.mjs";

// A drag stays in this display. A tab cannot be transferred to another owner.
const localDrag = { clear() {}, hover: () => null, drop: () => false };

export function AccountBrowserHeader({ id, browserHome, desktopRequest, finishRequest, reportWindow, path, visible, focused, onStatus, onClose }) {
  const tr = useTranslation();
  const header = useRef();
  const socket = useRef();
  const requestedTab = useRef();
  const historyRequests = useRef(new Map());
  const sequence = useRef(0);
  const requestHistory = useCallback(history => new Promise((resolve, reject) => {
    const ws = socket.current;
    const requestId = ++sequence.current;
    const finish = result => {
      clearTimeout(timer);
      historyRequests.current.delete(requestId);
      if (result) resolve(result);
      else reject(new Error(tr("浏览历史暂时不可用，请重试")));
    };
    const timer = setTimeout(finish, 10000);
    if (ws?.readyState !== WebSocket.OPEN) return finish();
    historyRequests.current.set(requestId, finish);
    ws.send(new TextEncoder().encode(JSON.stringify({ action: "history", requestId, history }) + "\n"));
  }), [tr]);
  const [state, setState] = useState(null);
  const [disconnected, setDisconnected] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [metadata, setMetadata] = useState({});
  const [rename, setRename] = useState(null);
  const callbacks = useRef();
  callbacks.current = { onStatus };
  useEffect(() => {
    if (!visible) return;
    const ws = socket.current = new WebSocket(runtimeSocketURL(path + "/browser-tabs"));
    ws.binaryType = "arraybuffer";
    // SSH is a byte stream. One frame may contain partial UTF-8 or several snapshots.
    let pending = "";
    const decoder = new TextDecoder();
    ws.onmessage = ({ data }) => {
      pending += decoder.decode(data, { stream: true });
      const lines = pending.split("\n");
      pending = lines.pop();
      if (pending.length > 4 * 1024 * 1024) return ws.close();
      for (const line of lines) {
        const next = JSON.parse(line);
        if (next.requestId !== undefined) historyRequests.current.get(next.requestId)?.(next.history);
        else if (next.error) {
          requestedTab.current = undefined;
          callbacks.current.onStatus?.(tr("操作失败"));
        } else {
          if (requestedTab.current && (requestedTab.current === next.active || !next.tabs.some(t => t.id === requestedTab.current))) {
            requestedTab.current = undefined;
          }
          setDisconnected(false);
          setState(next);
        }
      }
    };
    const cancelRequests = () => {
      requestedTab.current = undefined;
      for (const finish of historyRequests.current.values()) finish();
    };
    ws.onclose = () => {
      cancelRequests();
      setState(null);
      setDisconnected(true);
    };
    return () => {
      cancelRequests();
      ws.onmessage = ws.onclose = null;
      ws.close();
      setState(null);
      socket.current = null;
    };
  }, [path, visible, tr, attempt]);

  const tabs = orderedTabs(state?.tabs || [], metadata).map(item => {
    if (item.failure) return { ...item, title: item.failure === "netTimeout" ? tr("连接超时") : tr("连接失败") };
    return item.loading ? { ...item, title: tr("正在连接…") } : item;
  });
  const tab = tabs.find(item => item.id === state?.active);
  const send = (action, id = tab?.id, url) => {
    const ws = socket.current;
    if (ws?.readyState !== WebSocket.OPEN) return false;
    ws.send(new TextEncoder().encode(JSON.stringify({ action, id, url }) + "\n"));
    if (action === "select") requestedTab.current = id;
    return true;
  };
  const showing = !!tab && visible;
  useEffect(() => {
    reportWindow(id, showing);
    return () => reportWindow(id, false);
  }, [id, showing, reportWindow]);
  useEffect(() => {
    if (!state || !visible || !desktopRequest) return;
    if (tab && !send("desktop")) return;
    finishRequest(desktopRequest);
  }, [state, visible, desktopRequest, finishRequest]);
  const initialized = useRef(new Set());
  useEffect(() => {
    if (!showing || !focused || desktopRequest || !browserHome) return;
    const seen = initialized.current;
    for (const id of seen) if (!tabs.some(item => item.id === id)) seen.delete(id);
    if (seen.has(tab.id)) return;
    if (tab.url === "about:newtab" && send("home", tab.id, browserHome)) seen.add(tab.id);
  }, [state, showing, focused, desktopRequest, browserHome]);
  const open = (url = browserHome) => send("new", undefined, url);
  const navigate = address => {
    try { send("navigate", tab.id, normalizeURL(address)); }
    catch (error) { onStatus?.(error.message); }
  };
  useEffect(() => {
    if (!tab || !visible || !focused) return;
    const command = event => {
      if (event.detail === "newTab") open();
      else if (event.detail === "closeTab") send("close");
      else return;
      event.preventDefault();
    };
    const shortcut = event => {
      if (event.defaultPrevented || event.isComposing || event.altKey ||
          document.querySelector('[role="dialog"]') || !(event.metaKey || event.ctrlKey)) return;
      const key = event.key.toLowerCase();
      if (key === "tab" && event.ctrlKey) {
        const delta = event.shiftKey ? -1 : 1;
        // Repeated shortcuts can arrive before the first selection returns.
        // Only cycle from the request; the address and actions stay confirmed.
        const from = tabs.find(item => item.id === requestedTab.current) || tab;
        send("select", tabs[(tabs.indexOf(from) + delta + tabs.length) % tabs.length].id);
      } else if (event.shiftKey) return;
      else if (isHistoryShortcut(event)) document.dispatchEvent(new Event("cage-show-history"));
      else if (key === "l") {
        const input = header.current.querySelector(".address-bar input");
        input.focus();
        input.select();
      } else if (key === "t") open();
      else if (key === "w") send("close");
      else if (key === "r") send("reload");
      else return;
      event.preventDefault();
      event.stopPropagation();
    };
    window.addEventListener("browser-tab-command", command);
    window.addEventListener("keydown", shortcut, true);
    return () => {
      window.removeEventListener("browser-tab-command", command);
      window.removeEventListener("keydown", shortcut, true);
    };
  });
  if (disconnected && !tab) return <button onClick={() => {
    setDisconnected(false);
    setAttempt(value => value + 1);
  }}>{tr("重新连接")}</button>;
  if (!tab) return null;
  return <div className="browser-headers" ref={header}>
    <div className="browser-header-cell">
      <BrowserHeader accountView historyRequest={requestHistory} tab={tab} tabs={tabs} focused={visible && focused} ready metadata={metadata}
        splitDrag={localDrag} back={state.back} forward={state.forward} onStatus={onStatus}
        onSelect={id => send("select", id)} onClose={item => send("close", item.id)}
        onRename={item => setRename({ id: item.id, title: tabName(item, metadata, "", tr) })}
        onPin={id => setMetadata(old => ({ ...old, [id]: { ...old[id], pinned: !old[id]?.pinned } }))}
        onReorder={(_from, _to, order) => setMetadata(old => ({ ...old, order }))}
        onNew={() => open()} onOpen={open} onNavigate={navigate}
        action={route => send(route.slice("/browser/".length))}
        onSettings={mode => send(mode)} onCloseBrowser={onClose} />
      {tab.failure && <div className="account-browser-failure" role="alert">
        <strong>{tab.title}</strong>
        <button onClick={() => send("reload")}>{tr("重新加载网页")}</button>
      </div>}
      {rename && <Modal title={tr("重命名标签")} onClose={() => setRename(null)}>
        <form onSubmit={event => {
          event.preventDefault();
          setMetadata(old => ({ ...old, [rename.id]: { ...old[rename.id], title: rename.title.trim() } }));
          setRename(null);
        }}>
          <label>{tr("标签名称")}<input maxLength={100} value={rename.title}
            onChange={event => setRename({ ...rename, title: event.target.value })} /></label>
          <button className="primary">{tr("保存名称")}</button>
        </form>
      </Modal>}
    </div>
  </div>;
}
