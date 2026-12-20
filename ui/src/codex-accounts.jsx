import React, { useCallback, useEffect, useRef, useState } from "react";
import { api } from "./api";
import { useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";
import "./codex-accounts.css";

function formatSize(bytes) {
  let v = Math.max(0, Number(bytes) || 0);
  const units = ["B", "KB", "MB", "GB", "TB"];
  let idx = 0;
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024;
    idx++;
  }
  return idx === 0 ? `${Math.round(v)}B` : `${v.toFixed(1)}${units[idx]}`;
}

function formatShortCountdown(resetAt) {
  const ts = Number(resetAt) || 0;
  if (!ts) return "";
  const diff = ts - Math.floor(Date.now() / 1000);
  if (diff <= 0) return "0m";
  const d = Math.floor(diff / 86400);
  const h = Math.floor((diff % 86400) / 3600);
  const m = Math.floor((diff % 3600) / 60);
  if (d > 0) return `${d}d${h}h`;
  if (h > 0) return `${h}h${m}m`;
  return `${Math.max(1, m)}m`;
}

function effectivePercent(win) {
  if (!win) return 0;
  const resetAt = Number(win.reset_at) || 0;
  if (resetAt > 0 && Math.floor(Date.now() / 1000) >= resetAt) return 0;
  return Math.max(0, Math.min(100, Number(win.used_percent) || 0));
}

function shortVersion(ver) {
  if (!ver) return "";
  const parts = String(ver).split(".");
  return parts.length >= 2 ? `${parts[0]}.${parts[1]}` : String(ver);
}

function QuotaRow({ label, win }) {
  const pct = effectivePercent(win);
  const rounded = Math.round(pct);
  const barClass = pct >= 90 ? "ca-q-fill danger" : pct >= 70 ? "ca-q-fill warn" : "ca-q-fill";
  const rst = formatShortCountdown(win.reset_at);
  return (
    <div className="ca-quota-row">
      <span className="ca-q-lbl">{label}</span>
      <div
        className="ca-q-track"
        role="progressbar"
        aria-label={label}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={rounded}
      >
        <div className={barClass} style={{ width: `${pct}%` }} />
      </div>
      <span className="ca-q-val">
        {rounded}%
        {rst ? <span className="ca-q-reset">{rst}</span> : null}
      </span>
    </div>
  );
}

export function CodexAccountsPanel({
  running = false,
  environmentBusy = false,
  onConfirm,
  onStatus,
  onOpenBrowser,
  onOpenCodex,
  onCodexChanged,
}) {
  const tr = useTranslation();
  const [data, setData] = useState(null);
  const [busy, setBusy] = useState(false);
  const [banner, setBanner] = useState(null);
  const [panel, setPanel] = useState(""); // "", "create", "edit", "settings"
  const [createName, setCreateName] = useState("");
  const [createNote, setCreateNote] = useState("");
  const [switchNow, setSwitchNow] = useState(true);
  const [editId, setEditId] = useState("");
  const [editName, setEditName] = useState("");
  const [editNote, setEditNote] = useState("");
  const [pruneApt, setPruneApt] = useState(true);
  const [th5, setTh5] = useState("95");
  const [th7, setTh7] = useState("95");
  const [policy, setPolicy] = useState("most_headroom");
  const [notifyOnly, setNotifyOnly] = useState(false);
  const [autoSwitch, setAutoSwitch] = useState(false);
  const [autoPrune, setAutoPrune] = useState(true);
  const [autoUpdate, setAutoUpdate] = useState(false);

  const mountedRef = useRef(true);
  const busyRef = useRef(false);
  const loadAbortRef = useRef(null);
  const autoDraftDirtyRef = useRef(false);
  const prevEnvBusyRef = useRef(environmentBusy);
  const lastCodexRunningRef = useRef(null);
  const onCodexChangedRef = useRef(onCodexChanged);
  onCodexChangedRef.current = onCodexChanged;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      loadAbortRef.current?.abort();
      loadAbortRef.current = null;
    };
  }, []);

  const notifyCodexChanged = useCallback((codex, force = false) => {
    if (!codex || typeof codex.running !== "boolean") return;
    if (force || lastCodexRunningRef.current !== codex.running) {
      lastCodexRunningRef.current = codex.running;
      onCodexChangedRef.current?.(codex);
    }
  }, []);

  const syncSettingsDraft = useCallback((next, { preserveAutoDraft = false } = {}) => {
    const settings = next?.settings || {};
    const auto = settings.auto_switch || {};
    setAutoPrune(settings.auto_prune_on_switch !== false);
    setAutoUpdate(Boolean(settings.auto_update_on_switch));
    if (!preserveAutoDraft && !autoDraftDirtyRef.current) {
      setAutoSwitch(Boolean(auto.enabled));
      setTh5(String(auto.threshold_5h ?? 95));
      setTh7(String(auto.threshold_7d ?? 95));
      setPolicy(auto.policy || "most_headroom");
      setNotifyOnly(Boolean(auto.notify_only));
    }
  }, []);

  const applyData = useCallback((next, { preserveAutoDraft = false } = {}) => {
    if (!mountedRef.current) return;
    setData(next);
    syncSettingsDraft(next, { preserveAutoDraft });
  }, [syncSettingsDraft]);

  const runAction = useCallback(async (fn, prefix = "", { silent = false } = {}) => {
    if (busyRef.current) return false;
    busyRef.current = true;
    if (!silent && mountedRef.current) setBusy(true);
    try {
      await fn();
      return true;
    } catch (err) {
      if (!mountedRef.current || err?.name === "AbortError") return false;
      const msg = localizeBackendMessage(err?.message || String(err), tr);
      setBanner({ kind: "error", text: prefix ? `${prefix}: ${msg}` : msg });
      return false;
    } finally {
      busyRef.current = false;
      if (!silent && mountedRef.current) setBusy(false);
    }
  }, [tr]);

  const loadStatus = useCallback(async ({ silent = false, notify = false } = {}) => {
    if (!running || !mountedRef.current) return;
    if (silent && busyRef.current) return;
    loadAbortRef.current?.abort();
    const controller = new AbortController();
    loadAbortRef.current = controller;
    await runAction(async () => {
      try {
        const next = await api("/codex-accounts", undefined, undefined, {}, { signal: controller.signal });
        if (!mountedRef.current || controller.signal.aborted) return;
        applyData(next, { preserveAutoDraft: autoDraftDirtyRef.current });
        notifyCodexChanged(next?.codex, notify);
        if (next?.recovered && mountedRef.current) {
          setBanner({ kind: "success", text: tr("已自动恢复上次未完成的切换。") });
        }
      } finally {
        if (loadAbortRef.current === controller) loadAbortRef.current = null;
      }
    }, tr("读取失败"), { silent });
  }, [running, runAction, applyData, notifyCodexChanged, tr]);

  useEffect(() => {
    if (!running) {
      loadAbortRef.current?.abort();
      loadAbortRef.current = null;
      autoDraftDirtyRef.current = false;
      lastCodexRunningRef.current = null;
      setData(null);
      setBanner(null);
      setPanel("");
      setCreateName("");
      setCreateNote("");
      setEditId("");
      setEditName("");
      setEditNote("");
      return;
    }
    void loadStatus();
  }, [running, loadStatus]);

  useEffect(() => {
    const wasBusy = prevEnvBusyRef.current;
    prevEnvBusyRef.current = environmentBusy;
    if (wasBusy && !environmentBusy && running) {
      void loadStatus({ silent: true, notify: true });
    }
  }, [environmentBusy, running, loadStatus]);

  useEffect(() => {
    if (!running) return;
    let timer = null;
    const stopTimer = () => {
      if (timer) {
        clearInterval(timer);
        timer = null;
      }
    };
    const startTimer = () => {
      stopTimer();
      if (document.hidden) return;
      timer = setInterval(() => {
        if (!document.hidden && !busyRef.current && !environmentBusy) {
          void loadStatus({ silent: true });
        }
      }, 60000);
    };
    const onVisibility = () => {
      if (document.hidden) {
        stopTimer();
      } else {
        if (!busyRef.current && !environmentBusy) void loadStatus({ silent: true });
        startTimer();
      }
    };
    startTimer();
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      stopTimer();
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [running, environmentBusy, loadStatus]);

  useEffect(() => {
    if (!panel) return;
    const onKeyDown = (event) => {
      if (event.key !== "Escape") return;
      if (document.querySelector('[role="dialog"]')) return;
      event.preventDefault();
      event.stopPropagation();
      event.stopImmediatePropagation();
      setPanel("");
    };
    window.addEventListener("keydown", onKeyDown, true);
    return () => window.removeEventListener("keydown", onKeyDown, true);
  }, [panel]);

  const disabled = busy || environmentBusy || !running;

  const refreshQuota = (selector = "") => runAction(async () => {
    if (mountedRef.current) setBanner({ kind: "info", text: tr("正在查询额度…") });
    const next = await api("/codex-accounts/refresh-quota", { selector });
    if (!mountedRef.current) return;
    applyData(next, { preserveAutoDraft: true });
    setBanner({ kind: "success", text: tr("额度已更新。") });
  }, tr("查询失败"));

  const switchProfile = async (profile) => {
    if (data?.codex?.running && onConfirm) {
      const ok = await onConfirm({
        title: tr("切换账号"),
        body: tr("关闭 Codex 并切换到「{0}」？", profile.name),
        confirm: tr("切换"),
      });
      if (!ok || !mountedRef.current) return;
    }
    await runAction(async () => {
      setBanner({ kind: "info", text: tr("正在切换至「{0}」…", profile.name) });
      const next = await api("/codex-accounts/switch", { selector: profile.id, restart_app: true });
      if (!mountedRef.current) return;
      applyData(next, { preserveAutoDraft: true });
      notifyCodexChanged(next?.codex, true);
      setBanner({ kind: "success", text: tr("已切换至「{0}」。", profile.name) });
      onStatus?.(tr("已切换至「{0}」", profile.name));
    }, tr("切换失败"));
  };

  const switchBest = async () => {
    const rec = (data?.profiles || []).find((p) => p.id === data?.recommended_id);
    if (!rec) return;
    if (data?.codex?.running && onConfirm) {
      const ok = await onConfirm({
        title: tr("切换账号"),
        body: tr("关闭 Codex 并切换到「{0}」？", rec.name),
        confirm: tr("切换"),
      });
      if (!ok || !mountedRef.current) return;
    }
    await runAction(async () => {
      setBanner({ kind: "info", text: tr("正在切换至最优账号「{0}」…", rec.name) });
      const next = await api("/codex-accounts/switch-best", { restart_app: true });
      if (!mountedRef.current) return;
      applyData(next, { preserveAutoDraft: true });
      notifyCodexChanged(next?.codex, true);
      const targetName = (next?.profiles || []).find((p) => p.active)?.name || rec.name;
      setBanner({ kind: "success", text: tr("已切换至「{0}」。", targetName) });
      onStatus?.(tr("已切换至「{0}」", targetName));
    }, tr("切换失败"));
  };

  const submitCreate = () => runAction(async () => {
    const name = createName.trim();
    if (!name) throw new Error(tr("请输入账号名称"));
    setBanner({ kind: "info", text: tr("正在创建「{0}」…", name) });
    const next = await api("/codex-accounts/create", {
      name,
      note: createNote.trim(),
      switch_now: switchNow,
      restart_app: true,
    });
    if (!mountedRef.current) return;
    applyData(next, { preserveAutoDraft: true });
    if (switchNow) notifyCodexChanged(next?.codex, true);
    setCreateName("");
    setCreateNote("");
    setPanel("");
    setBanner({ kind: "success", text: tr("已创建「{0}」。", name) });
  }, tr("创建失败"));

  const submitEdit = () => runAction(async () => {
    if (!editId) return;
    const name = editName.trim();
    if (!name) throw new Error(tr("请输入账号名称"));
    const next = await api("/codex-accounts/update", {
      selector: editId,
      name,
      note: editNote.trim(),
    });
    if (!mountedRef.current) return;
    applyData(next, { preserveAutoDraft: true });
    setEditId("");
    setEditName("");
    setEditNote("");
    setPanel("");
    setBanner({ kind: "success", text: tr("已保存。") });
  }, tr("保存失败"));

  const deleteProfile = async (profile) => {
    if (onConfirm) {
      const ok = await onConfirm({
        title: tr("删除账号"),
        body: tr("彻底删除「{0}」及其私有数据？", profile.name),
        confirm: tr("删除"),
      });
      if (!ok || !mountedRef.current) return;
    }
    await runAction(async () => {
      const next = await api(`/codex-accounts/${encodeURIComponent(profile.id)}`, undefined, "DELETE");
      if (!mountedRef.current) return;
      applyData(next, { preserveAutoDraft: true });
      setBanner({ kind: "success", text: tr("已删除「{0}」。", profile.name) });
    }, tr("删除失败"));
  };

  const togglePool = (profile, enabled) => runAction(async () => {
    const next = await api("/codex-accounts/settings", { pool_selector: profile.id, auto_pool: enabled });
    if (!mountedRef.current) return;
    applyData(next, { preserveAutoDraft: true });
  }, tr("设置失败"));

  const setDataMode = (mode) => runAction(async () => {
    const next = await api("/codex-accounts/settings", { data_mode: mode });
    if (!mountedRef.current) return;
    applyData(next, { preserveAutoDraft: true });
    const label = mode === "shared" ? tr("全互通") : mode === "light" ? tr("轻互通") : tr("完全隔离");
    setBanner({ kind: "success", text: tr("数据模式：{0}", label) });
  }, tr("切换模式失败"));

  const toggleSettingFlag = async (field, val) => {
    const isPrune = field === "auto_prune_on_switch";
    const prev = isPrune ? autoPrune : autoUpdate;
    const setter = isPrune ? setAutoPrune : setAutoUpdate;
    setter(val);
    const ok = await runAction(async () => {
      const next = await api("/codex-accounts/settings", { [field]: val });
      if (!mountedRef.current) return;
      applyData(next, { preserveAutoDraft: true });
    }, tr("设置失败"));
    if (!ok && mountedRef.current) setter(prev);
  };

  const saveAutoSwitchSettings = () => runAction(async () => {
    const next = await api("/codex-accounts/settings", {
      auto_switch: {
        enabled: autoSwitch,
        threshold_5h: Math.max(1, Math.min(100, Number(th5) || 95)),
        threshold_7d: Math.max(1, Math.min(100, Number(th7) || 95)),
        policy,
        notify_only: notifyOnly,
      },
    });
    if (!mountedRef.current) return;
    autoDraftDirtyRef.current = false;
    applyData(next);
    setBanner({ kind: "success", text: tr("策略已保存。") });
  }, tr("保存失败"));

  const mergeShared = async () => {
    if (onConfirm) {
      const ok = await onConfirm({
        title: tr("合并历史会话"),
        body: tr("合并全部账号历史项目与会话到共享区并脱敏（自动备份原元数据）？"),
        confirm: tr("合并"),
      });
      if (!ok || !mountedRef.current) return;
    }
    await runAction(async () => {
      setBanner({ kind: "info", text: tr("正在合并并脱敏历史会话…") });
      const next = await api("/codex-accounts/merge-shared", { restart_app: true });
      if (!mountedRef.current) return;
      applyData(next, { preserveAutoDraft: true });
      notifyCodexChanged(next?.codex, true);
      const m = next?.merge || {};
      setBanner({
        kind: "success",
        text: tr("已合并：新增 {0} 条 / 共 {1} 条，释放 {2}", m.threads_added || 0, m.total_threads || 0, formatSize(m.freed_bytes || 0)),
      });
    }, tr("合并失败"));
  };

  const pruneNow = () => runAction(async () => {
    setBanner({ kind: "info", text: tr("正在清理冗余文件与缓存…") });
    const next = await api("/codex-accounts/prune", {
      include_apt: pruneApt,
      include_user_caches: false,
      stop_if_running: false,
    });
    if (!mountedRef.current) return;
    applyData(next, { preserveAutoDraft: true });
    notifyCodexChanged(next?.codex, true);
    setBanner({
      kind: "success",
      text: tr("已释放 {0}，当前可用 {1}", formatSize(next?.prune?.freed_bytes || 0), formatSize(next?.disk?.free_bytes || 0)),
    });
  }, tr("瘦身失败"));

  const checkVersion = () => runAction(async () => {
    setBanner({ kind: "info", text: tr("正在检查官方源 Codex 版本…") });
    const next = await api("/codex-accounts/app-version", { refresh_apt: true });
    if (!mountedRef.current) return;
    let v;
    if (Array.isArray(next?.profiles)) {
      applyData(next, { preserveAutoDraft: true });
      v = next.app_version || {};
    } else {
      v = next?.app_version && typeof next.app_version === "object" ? next.app_version : (next || {});
      setData((prev) => prev ? { ...prev, app_version: { ...(prev.app_version || {}), ...v } } : { app_version: v, profiles: [] });
    }
    if (v.error) {
      setBanner({ kind: "error", text: localizeBackendMessage(v.error, tr) });
    } else {
      setBanner({
        kind: v.update_available ? "info" : "success",
        text: v.update_available && v.candidate
          ? tr("发现新版本 {0} → {1}", v.installed || "?", v.candidate)
          : tr("已是最新 {0}", v.installed || ""),
      });
    }
  }, tr("版本检查失败"));

  const updateCodexApp = async () => {
    const v = data?.app_version || {};
    if (onConfirm) {
      const ok = await onConfirm({
        title: tr("更新 Codex"),
        body: v.candidate ? tr("通过官方源更新至 {0} 并重启？", v.candidate) : tr("通过官方源检查并更新 Codex？"),
        confirm: tr("更新"),
      });
      if (!ok || !mountedRef.current) return;
    }
    await runAction(async () => {
      setBanner({ kind: "info", text: tr("已提交官方源更新任务，请等待完成…") });
      await api("/codex-accounts/app-update", {});
      if (!mountedRef.current) return;
      onStatus?.(tr("正在后台更新 Codex，可在状态栏查看进度"));
    }, tr("发起更新失败"));
  };

  if (!running) {
    return (
      <div className="ca-shell">
        <div className="ca-empty">{tr("环境未启动，启动后可管理 Codex 账号、额度与磁盘。")}</div>
      </div>
    );
  }

  const profiles = data?.profiles || [];
  const recommended = profiles.find((p) => p.id === data?.recommended_id);
  const ver = data?.app_version || {};
  const freeBytes = Number(data?.disk?.free_bytes) || 0;
  const freeGb = freeBytes / (1024 * 1024 * 1024);
  const diskCls = freeGb < 1.5 ? "ca-chip ca-chip-btn danger" : freeGb < 3.0 ? "ca-chip ca-chip-btn warn" : "ca-chip ca-chip-btn";
  const currentMode = data?.settings?.data_mode || "shared";

  return (
    <div className="ca-shell">
      <header className="ca-topbar">
        <div className="ca-brand-row">
          <span className={data?.codex?.running ? "ca-chip running" : "ca-chip"}>
            <i className="ca-dot" />
            {data?.codex?.running ? tr("Codex 运行中") : tr("Codex 已停止")}
          </span>
          {ver.installed ? (
            <button
              type="button"
              className={ver.update_available && ver.candidate ? "ca-chip ca-chip-btn update" : "ca-chip ca-chip-btn"}
              disabled={disabled}
              title={ver.update_available && ver.candidate
                ? tr("点击更新：{0} → {1}", ver.installed, ver.candidate)
                : tr("当前版本 {0}，点击检查更新", ver.installed)}
              onClick={() => (ver.update_available ? void updateCodexApp() : void checkVersion())}
            >
              {ver.update_available && ver.candidate ? `↑ ${shortVersion(ver.candidate)}` : `v${shortVersion(ver.installed)}`}
            </button>
          ) : null}
          {freeBytes > 0 ? (
            <button
              type="button"
              className={diskCls}
              disabled={disabled}
              aria-expanded={panel === "settings"}
              title={tr("可回收 {0}", formatSize(data?.reclaimable_bytes || 0))}
              onClick={() => setPanel(panel === "settings" ? "" : "settings")}
            >
              {tr("余 {0}", formatSize(freeBytes))}
            </button>
          ) : null}
        </div>
        <div className="ca-toolbar">
          <button type="button" className="ca-btn" disabled={disabled} onClick={() => void loadStatus()}>{tr("刷新")}</button>
          <button type="button" className="ca-btn" disabled={disabled} onClick={() => void refreshQuota("")}>{tr("查额度")}</button>
          {recommended ? (
            <button
              type="button"
              className="ca-btn ca-btn-soft ca-btn-best"
              disabled={disabled}
              title={tr("切最优·{0}", recommended.name)}
              onClick={() => void switchBest()}
            >
              {tr("切最优·{0}", recommended.name)}
            </button>
          ) : null}
          {onOpenBrowser ? (
            <button type="button" className="ca-btn" disabled={disabled} onClick={() => onOpenBrowser("https://chatgpt.com/codex")}>{tr("网页登录")}</button>
          ) : null}
          <button
            type="button"
            className="ca-btn ca-btn-primary"
            disabled={disabled}
            aria-expanded={panel === "create"}
            onClick={() => setPanel(panel === "create" ? "" : "create")}
          >
            {tr("+ 新号")}
          </button>
          <button
            type="button"
            className="ca-btn ca-btn-icon"
            disabled={disabled}
            aria-label={tr("设置")}
            aria-expanded={panel === "settings"}
            title={tr("设置")}
            onClick={() => setPanel(panel === "settings" ? "" : "settings")}
          >
            ⚙
          </button>
        </div>
      </header>

      {banner ? (
        <section className={`ca-banner ${banner.kind || "info"}`} role="status">
          <span>{banner.text}</span>
          <button
            type="button"
            className="ca-btn ca-btn-xs ca-btn-ghost"
            disabled={disabled}
            aria-label={tr("关闭")}
            title={tr("关闭")}
            onClick={() => setBanner(null)}
          >
            ✕
          </button>
        </section>
      ) : null}

      {panel === "create" ? (
        <section className="ca-panel" aria-label={tr("新建账号")}>
          <form className="ca-panel-row" onSubmit={(e) => { e.preventDefault(); void submitCreate(); }}>
            <input
              className="ca-input"
              autoFocus
              disabled={disabled}
              placeholder={tr("账号名")}
              maxLength={48}
              value={createName}
              onChange={(e) => setCreateName(e.target.value)}
            />
            <input
              className="ca-input"
              disabled={disabled}
              placeholder={tr("备注（可选）")}
              maxLength={160}
              value={createNote}
              onChange={(e) => setCreateNote(e.target.value)}
            />
            <label className="ca-chk">
              <input
                type="checkbox"
                disabled={disabled}
                checked={switchNow}
                onChange={(e) => setSwitchNow(e.target.checked)}
              />
              {tr("立即切换")}
            </label>
            <button type="submit" className="ca-btn ca-btn-primary" disabled={disabled}>{tr("创建")}</button>
            <button
              type="button"
              className="ca-btn ca-btn-ghost"
              disabled={disabled}
              aria-label={tr("关闭")}
              title={tr("关闭")}
              onClick={() => setPanel("")}
            >
              ✕
            </button>
          </form>
        </section>
      ) : null}

      {panel === "edit" ? (
        <section className="ca-panel" aria-label={tr("编辑账号")}>
          <form className="ca-panel-row" onSubmit={(e) => { e.preventDefault(); void submitEdit(); }}>
            <input
              className="ca-input"
              autoFocus
              disabled={disabled}
              placeholder={tr("账号名")}
              maxLength={48}
              value={editName}
              onChange={(e) => setEditName(e.target.value)}
            />
            <input
              className="ca-input"
              disabled={disabled}
              placeholder={tr("备注（可选）")}
              maxLength={160}
              value={editNote}
              onChange={(e) => setEditNote(e.target.value)}
            />
            <button type="submit" className="ca-btn ca-btn-primary" disabled={disabled}>{tr("保存")}</button>
            <button
              type="button"
              className="ca-btn ca-btn-ghost"
              disabled={disabled}
              aria-label={tr("关闭")}
              title={tr("关闭")}
              onClick={() => setPanel("")}
            >
              ✕
            </button>
          </form>
        </section>
      ) : null}

      {panel === "settings" ? (
        <section className="ca-panel ca-settings-grid" aria-label={tr("设置")}>
          <div className="ca-setting-group">
            <div className="ca-setting-title">{tr("数据与磁盘")}</div>
            <div className="ca-seg-row">
              {[["shared", tr("全互通")], ["light", tr("轻互通")], ["isolated", tr("隔离")]].map(([mode, lbl]) => (
                <button
                  key={mode}
                  type="button"
                  disabled={disabled}
                  className={currentMode === mode ? "ca-seg-btn active" : "ca-seg-btn"}
                  onClick={() => void setDataMode(mode)}
                >
                  {lbl}
                </button>
              ))}
            </div>
            <div className="ca-stat-line">
              <span>{tr("共享 {0}", formatSize(data?.shared_size_bytes || 0))}</span>
              <span>{tr("可回收 {0}", formatSize(data?.reclaimable_bytes || 0))}</span>
            </div>
            <div className="ca-control-row">
              <button type="button" className="ca-btn ca-btn-xs" disabled={disabled} onClick={() => void mergeShared()}>{tr("合并历史会话")}</button>
              <label className="ca-chk">
                <input
                  type="checkbox"
                  disabled={disabled}
                  checked={pruneApt}
                  onChange={(e) => setPruneApt(e.target.checked)}
                />
                {tr("含包缓存")}
              </label>
              <button type="button" className="ca-btn ca-btn-xs ca-btn-soft" disabled={disabled} onClick={() => void pruneNow()}>{tr("立即瘦身")}</button>
            </div>
            <label className="ca-chk">
              <input
                type="checkbox"
                disabled={disabled}
                checked={autoPrune}
                onChange={(e) => void toggleSettingFlag("auto_prune_on_switch", e.target.checked)}
              />
              {tr("切号自动瘦身")}
            </label>
          </div>

          <div className="ca-setting-group">
            <div className="ca-setting-title">{tr("自动切号")}</div>
            <label className="ca-chk">
              <input
                type="checkbox"
                disabled={disabled}
                checked={autoSwitch}
                onChange={(e) => {
                  autoDraftDirtyRef.current = true;
                  setAutoSwitch(e.target.checked);
                }}
              />
              {tr("启用阈值监测")}
            </label>
            <div className="ca-control-row">
              <label className="ca-mini-field">
                <span>5h%</span>
                <input
                  className="ca-input-num"
                  disabled={disabled}
                  type="number"
                  min="1"
                  max="100"
                  value={th5}
                  onChange={(e) => {
                    autoDraftDirtyRef.current = true;
                    setTh5(e.target.value);
                  }}
                />
              </label>
              <label className="ca-mini-field">
                <span>7d%</span>
                <input
                  className="ca-input-num"
                  disabled={disabled}
                  type="number"
                  min="1"
                  max="100"
                  value={th7}
                  onChange={(e) => {
                    autoDraftDirtyRef.current = true;
                    setTh7(e.target.value);
                  }}
                />
              </label>
              <select
                className="ca-select-sm"
                disabled={disabled}
                value={policy}
                onChange={(e) => {
                  autoDraftDirtyRef.current = true;
                  setPolicy(e.target.value);
                }}
              >
                <option value="most_headroom">{tr("剩余最多")}</option>
                <option value="earliest_reset">{tr("最快重置")}</option>
              </select>
            </div>
            <div className="ca-control-row">
              <label className="ca-chk">
                <input
                  type="checkbox"
                  disabled={disabled}
                  checked={notifyOnly}
                  onChange={(e) => {
                    autoDraftDirtyRef.current = true;
                    setNotifyOnly(e.target.checked);
                  }}
                />
                {tr("仅提醒")}
              </label>
              <button type="button" className="ca-btn ca-btn-xs ca-btn-primary" disabled={disabled} onClick={() => void saveAutoSwitchSettings()}>{tr("保存策略")}</button>
            </div>
          </div>

          <div className="ca-setting-group">
            <div className="ca-setting-title">{tr("版本")}</div>
            <div className="ca-stat-line">
              {ver.installed
                ? (ver.update_available && ver.candidate ? `${ver.installed} → ${ver.candidate}` : tr("当前 {0}", ver.installed))
                : tr("未读取到版本")}
            </div>
            <div className="ca-control-row">
              <button type="button" className="ca-btn ca-btn-xs" disabled={disabled} onClick={() => void checkVersion()}>{tr("检查更新")}</button>
              {ver.update_available ? (
                <button type="button" className="ca-btn ca-btn-xs ca-btn-primary" disabled={disabled} onClick={() => void updateCodexApp()}>{tr("一键更新")}</button>
              ) : null}
            </div>
            <label className="ca-chk">
              <input
                type="checkbox"
                disabled={disabled}
                checked={autoUpdate}
                onChange={(e) => void toggleSettingFlag("auto_update_on_switch", e.target.checked)}
              />
              {tr("切号时更新")}
            </label>
          </div>
        </section>
      ) : null}

      <div className="ca-grid">
        {!profiles.length ? (
          <div className="ca-empty">{data ? tr("暂无账号") : tr("加载中…")}</div>
        ) : profiles.map((p) => {
          const inPool = p.auto_pool !== false;
          const q = p.quota;
          const isRec = p.id === data?.recommended_id;
          return (
            <article key={p.id} className={p.active ? "ca-card active" : "ca-card"}>
              <div className="ca-card-head">
                <div className="ca-card-title-group">
                  <span className={`ca-status-dot ${p.active ? "on" : isRec ? "rec" : ""}`} />
                  <span className="ca-card-name" title={p.name}>{p.name}</span>
                  {p.plan ? <span className="ca-plan-tag">{p.plan}</span> : null}
                </div>
                {p.active ? (
                  <button
                    type="button"
                    className="ca-active-tag"
                    disabled={disabled}
                    onClick={() => onOpenCodex?.()}
                    title={tr("打开 Codex")}
                  >
                    {tr("使用中")}
                  </button>
                ) : (
                  <button type="button" className="ca-btn ca-btn-xs ca-btn-primary" disabled={disabled} onClick={() => void switchProfile(p)}>
                    {p.logged_in ? tr("切换") : tr("登录")}
                  </button>
                )}
              </div>

              <div className="ca-card-sub">
                <span className="ca-card-email" title={p.email || ""}>
                  {(p.email || (p.logged_in ? p.auth_mode || tr("已登录") : tr("未登录"))) + (p.duplicate_identity ? ` · ${tr("重复")}` : "")}
                </span>
                <span className="ca-card-meta">
                  <span>{formatSize(p.size_bytes)}</span>
                  <button
                    type="button"
                    disabled={disabled}
                    className={inPool ? "ca-pool-btn on" : "ca-pool-btn"}
                    title={inPool ? tr("参与自动切号，点击移出") : tr("不参与自动切号，点击加入")}
                    onClick={() => void togglePool(p, !inPool)}
                  >
                    {inPool ? tr("池✓") : tr("池×")}
                  </button>
                </span>
              </div>

              <div className="ca-quota-wrap">
                {!p.logged_in ? (
                  <span className="ca-q-empty">{tr("未登录")}</span>
                ) : !q || (!q.primary && !q.secondary) ? (
                  <span className={q?.error ? "ca-q-err" : "ca-q-empty"}>
                    {q?.error ? localizeBackendMessage(q.error, tr) : tr("无额度快照")}
                  </span>
                ) : (
                  <>
                    {q.primary ? <QuotaRow label="5h" win={q.primary} /> : null}
                    {q.secondary ? <QuotaRow label="7d" win={q.secondary} /> : null}
                    {q.error ? <span className="ca-q-err">{localizeBackendMessage(q.error, tr)}</span> : null}
                  </>
                )}
              </div>

              <div className="ca-card-actions">
                <div className="ca-action-left">
                  {p.logged_in ? (
                    <button type="button" className="ca-btn ca-btn-xs ca-btn-ghost" disabled={disabled} onClick={() => void refreshQuota(p.id)}>
                      {tr("查额度")}
                    </button>
                  ) : null}
                  <button
                    type="button"
                    className="ca-btn ca-btn-xs ca-btn-ghost"
                    disabled={disabled}
                    onClick={() => {
                      setEditId(p.id);
                      setEditName(p.name || "");
                      setEditNote(p.note || "");
                      setPanel("edit");
                    }}
                  >
                    {tr("编辑")}
                  </button>
                  {!p.active ? (
                    <button type="button" className="ca-btn ca-btn-xs ca-btn-ghost ca-btn-danger" disabled={disabled} onClick={() => void deleteProfile(p)}>
                      {tr("删除")}
                    </button>
                  ) : null}
                </div>
                {p.note ? <span className="ca-note-pill" title={p.note}>{p.note}</span> : null}
              </div>
            </article>
          );
        })}
      </div>
    </div>
  );
}
