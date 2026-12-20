import React, { useLayoutEffect, useRef, useState } from "react";
import { TerminalSquare } from "lucide-react";
import { AgentIcon } from "./agent-icon";
import { inSelectPopup } from "./select-popup";
import { useTranslation } from "./interface-language.mjs";
import { TERMINAL_LIMIT } from "./session-order.mjs";
import {
  terminalWorktreeNameValid,
  terminalWorktreeRequest,
} from "./terminal-menu-state.mjs";

export function TerminalMenu({ choice, busy, atLimit = false, onClose, onSelect }) {
  const tr = useTranslation();
  const menu = useRef(null);
  const [configuring, setConfiguring] = useState(false);
  const [worktree, setWorktree] = useState(false);
  const [worktreeName, setWorktreeName] = useState("");
  const close = useRef(onClose);
  close.current = onClose;
  useLayoutEffect(() => {
    const node = menu.current;
    const anchor = choice.anchor;
    if (!anchor?.isConnected) {
      close.current();
      return;
    }
    anchor.setAttribute("aria-expanded", "true");
    anchor.setAttribute("aria-controls", "terminal-create-menu");
    node.querySelector("button:not(:disabled)")?.focus();
    const dismiss = (restoreFocus = false) => {
      if (restoreFocus) anchor.focus();
      close.current();
    };
    const outside = (event) => {
      if (node.contains(event.target) || anchor.contains(event.target)) return;
      if (inSelectPopup(node, event.target)) return;
      dismiss();
    };
    const keydown = (event) => {
      if (event.defaultPrevented) return;
      if (event.key === "Escape" || !configuring && event.key === "Tab") {
        if (event.key === "Escape") event.preventDefault();
        event.stopPropagation();
        dismiss(true);
      } else if (!configuring && ["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) {
        event.preventDefault();
        const items = [...node.querySelectorAll("button:not(:disabled)")];
        const index = items.indexOf(document.activeElement);
        const next = event.key === "Home" ? 0 : event.key === "End" ? items.length - 1
          : (index + (event.key === "ArrowDown" ? 1 : -1) + items.length) % items.length;
        items[next]?.focus();
      }
    };
    const closeCommand = () => dismiss(true);
    document.addEventListener("click", outside, true);
    document.addEventListener("keydown", keydown);
    document.addEventListener("cage-close-modal", closeCommand);
    return () => {
      anchor.setAttribute("aria-expanded", "false");
      anchor.removeAttribute("aria-controls");
      document.removeEventListener("click", outside, true);
      document.removeEventListener("keydown", keydown);
      document.removeEventListener("cage-close-modal", closeCommand);
    };
  }, [choice, configuring]);

  const configureCode = () => {
    setWorktree(false);
    setWorktreeName("");
    setConfiguring(true);
  };
  if (configuring) {
    const worktreeError = worktree && !terminalWorktreeNameValid(worktreeName);
    return <div ref={menu} id="terminal-create-menu" className="terminal-create-menu terminal-create-form"
      role="group" aria-label={tr("新建 Codex 终端")}>
      <label className="check-line"><input type="checkbox" checked={worktree} disabled={busy}
        onChange={e => setWorktree(e.target.checked)} />{tr("在独立 Git 工作树中启动")}</label>
      {worktree && <>
        <label className="terminal-worktree-name">{tr("工作树名称")}
          <input type="text" value={worktreeName} disabled={busy} maxLength={64} spellCheck={false} autoComplete="off"
            placeholder={tr("留空自动生成")} aria-invalid={worktreeError || undefined}
            aria-describedby="terminal-worktree-note" onChange={e => setWorktreeName(e.target.value)} />
        </label>
        {worktreeError && <small role="alert">{tr("名称只能包含字母、数字、- 和 _，以字母或数字开头，最多 64 个字符，且不能全为数字")}</small>}
        <small id="terminal-worktree-note">{tr("工作树位于项目的 .codex/worktrees/<名称>，分支为 worktree-<名称>。")}</small>
      </>}
      <button className="primary" disabled={busy || worktreeError}
        onClick={() => onSelect("codex", undefined, undefined, terminalWorktreeRequest(worktree, worktreeName))}>{tr("创建 Codex 终端")}</button>
    </div>;
  }
  return (
    <div ref={menu} id="terminal-create-menu" className="menu terminal-create-menu" role="menu" aria-label={choice.split?.side === "right" ? tr("向右拆分") : choice.split?.side === "bottom" ? tr("向下拆分") : tr("新建终端")}
      aria-describedby={atLimit ? "terminal-limit-note" : undefined}>
      {atLimit && <p id="terminal-limit-note" className="terminal-limit-note">
        {tr("最多同时运行 {0} 个终端，请先关闭或归档不用的会话", TERMINAL_LIMIT)}
      </p>}
      <button role="menuitem" disabled={busy || atLimit} onClick={() => onSelect("shell")}>
        <TerminalSquare size={16} />{tr("普通终端")}
      </button>
      <button role="menuitem" disabled={busy || atLimit} onClick={configureCode}>
        <AgentIcon />{tr("Codex 终端")}
      </button>
    </div>
  );
}
