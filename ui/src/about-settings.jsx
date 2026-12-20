import React, { useEffect, useState } from "react";
import { ExternalLink } from "lucide-react";
import { api, native, nativeAvailable } from "./api";
import "./about-settings.css";
import { useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";

const repository = "https://github.com/XXiaer/codex-cage";
const upstreamRepository = "https://github.com/Lee-xeo/Claude-Cage";

export function AboutSettings() {
  const tr = useTranslation();
  const [build, setBuild] = useState(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  useEffect(() => {
    const controller = new AbortController();
    api("/client/about", undefined, undefined, {}, { signal: controller.signal })
      .then(setBuild).catch(error => { if (!controller.signal.aborted) setError(error.message); })
      .finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, []);
  const openExternal = (kind) => async (event) => {
    if (!nativeAvailable()) return;
    event.preventDefault();
    try { await native("appReference", { kind }); }
    catch (err) { setError(err.message); }
  };
  return <section className="about-settings" aria-label={tr("关于 Codex Cage")}>
    <div className="section-title"><h3>{tr("关于")}</h3><p>{tr("Codex Cage 独立定制版（已禁用自动更新）")}</p></div>
    <dl className="about-build">
      <div><dt>{tr("软件名称")}</dt><dd>Codex Cage</dd></div>
      <div><dt>{tr("软件版本")}</dt><dd>{loading ? tr("正在读取…") : build?.version || "0.2.7-codex.1"}</dd></div>
      <div><dt>{tr("更新策略")}</dt><dd>{tr("已禁用自动更新（独立定制版）")}</dd></div>
      <div>
        <dt>{tr("开源仓库")}</dt>
        <dd>
          <a href={repository} target="_blank" rel="noopener noreferrer" onClick={openExternal("source")}>
            XXiaer/codex-cage <ExternalLink size={13} aria-hidden="true" />
          </a>
        </dd>
      </div>
      <div>
        <dt>{tr("上游致谢")}</dt>
        <dd>
          {tr("基于")}{" "}
          <a href={upstreamRepository} target="_blank" rel="noopener noreferrer">
            Lee-xeo/Claude-Cage <ExternalLink size={13} aria-hidden="true" />
          </a>{" "}
          <code>v0.2.7</code>{" "}{tr("深度定制")}
        </dd>
      </div>
    </dl>
    {error && <p className="error-message" role="alert">{localizeBackendMessage(error, tr)}</p>}
  </section>;
}
