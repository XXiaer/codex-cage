import React from "react";
import { ExternalLink, Puzzle } from "lucide-react";
import { useTranslation } from "./interface-language.mjs";

export function BrowserExtensions({ onInternal }) {
  const tr = useTranslation();
  return <div className="browser-settings-links">
    <button onClick={() => onInternal("extensions")}>
      <ExternalLink size={15} />Firefox Add-ons
    </button>
    <span className="firefox-addons-shortcut">
      <Puzzle size={15} />{tr("Firefox 扩展管理")} <kbd>Ctrl + Shift + A</kbd>
    </span>
  </div>;
}
