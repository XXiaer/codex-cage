export const notificationModes = Object.freeze(["unfocused", "always", "off"]);

// Off until the user turns notifications on in Settings; enabling them is
// what asks the system for permission.
export const defaultNotificationPreferences = Object.freeze({
  turn_completion: "off",
  approval: "off",
  sound: true,
});

export function normalizeNotificationPreferences(raw) {
  const source = raw && typeof raw === "object" ? raw : {};
  return {
    turn_completion: notificationModes.includes(source.turn_completion)
      ? source.turn_completion
      : defaultNotificationPreferences.turn_completion,
    approval: notificationModes.includes(source.approval)
      ? source.approval
      : defaultNotificationPreferences.approval,
    sound: typeof source.sound === "boolean" ? source.sound : defaultNotificationPreferences.sound,
  };
}

const codexAccountEventKinds = new Set([
  "codex_auto_switch",
  "codex_quota_alert",
  "codex_update_available",
]);

export function notificationModeForEvent(prefs, kind) {
  const normalized = normalizeNotificationPreferences(prefs);
  if (kind === "turn_completed") return normalized.turn_completion;
  if (kind === "approval_requested") return normalized.approval;
  if (codexAccountEventKinds.has(kind)) {
    if (normalized.turn_completion === "off" && normalized.approval === "off") return "off";
    if (normalized.turn_completion === "always" || normalized.approval === "always") return "always";
    return "unfocused";
  }
  return "off";
}

export function shouldDeliverNotification(prefs, event, viewState = {}) {
  if (!event || typeof event !== "object" || !event.kind) return false;
  const mode = notificationModeForEvent(prefs, event.kind);
  if (mode === "off") return false;
  if (mode === "always") return true;
  if (codexAccountEventKinds.has(event.kind)) {
    // Suppress Codex account notices only when Cage is focused and the user is already viewing the accounts panel.
    return !(Boolean(viewState.windowFocused) && Boolean(viewState.viewingCodexAccounts));
  }
  // "unfocused": suppress only when Cage is focused AND the user is already viewing this terminal.
  return !(Boolean(viewState.windowFocused) && Boolean(viewState.viewingTerminal));
}

export function buildNotificationContent(event, tr = (text, ...values) =>
  values.length ? text.replace(/\{(\d+)\}/g, (match, index) => (Number(index) < values.length ? String(values[index]) : match)) : text,
) {
  const reason = typeof event?.workspace_name === "string" ? event.workspace_name.trim() : "";
  const target = typeof event?.terminal_title === "string" ? event.terminal_title.trim() : "";
  const label = [reason, target].filter(Boolean).join(" · ");
  if (event?.kind === "codex_update_available") {
    return {
      title: tr("发现 Codex 新版本"),
      body: target
        ? (reason ? tr("{0} · 可更新至 {1}", reason, target) : tr("可更新至 {0}，点击前往账号管理", target))
        : (reason || tr("官方源有新版本，点击前往账号管理")),
    };
  }
  if (event?.kind === "codex_auto_switch") {
    return {
      title: tr("已自动切换 Codex 账号"),
      body: reason && target
        ? tr("{0} · 已切换至「{1}」", reason, target)
        : target
          ? tr("已切换至「{0}」", target)
          : reason || tr("已切换至额度更充裕的账号"),
    };
  }
  if (event?.kind === "codex_quota_alert") {
    return {
      title: tr("Codex 额度已达阈值"),
      body: reason && target
        ? tr("{0} · 建议切换至「{1}」", reason, target)
        : target
          ? tr("建议切换至「{0}」", target)
          : reason || tr("请前往 Codex 账号管理切换账号"),
    };
  }
  if (event?.kind === "approval_requested") {
    return {
      title: tr("Codex 等待确认"),
      body: label ? tr("{0} · 点击前往终端处理", label) : tr("终端有操作等待确认，点击返回终端"),
    };
  }
  return {
    title: tr("Codex 已完成回复"),
    body: label ? tr("{0} · 点击返回终端", label) : tr("本轮回复已结束，点击返回终端"),
  };
}

export function createNotificationDeduplicator(limit = 256) {
  const seen = new Set();
  const order = [];
  return {
    admit(id) {
      if (typeof id !== "string" || !id) return true;
      if (seen.has(id)) return false;
      seen.add(id);
      order.push(id);
      if (order.length > limit) {
        seen.delete(order.shift());
      }
      return true;
    },
  };
}

export async function dispatchDesktopNotification(
  event,
  { prefs, viewState, nativeAvailable, native, tr, connectionId = "", dedup, webNotification = globalThis.Notification, onFocus } = {},
) {
  if (!event || !shouldDeliverNotification(prefs, event, viewState)) {
    return { delivered: false, reason: "suppressed" };
  }
  if (dedup && !dedup.admit(event.id)) {
    return { delivered: false, reason: "duplicate" };
  }
  const normalized = normalizeNotificationPreferences(prefs);
  const { title, body } = buildNotificationContent(event, tr);
  const targetPayload = {
    kind: event.kind || "",
    terminal_id: event.terminal_id || "",
    connection_id: connectionId || "",
  };
  if (nativeAvailable?.()) {
    return native("showNotification", {
      id: event.id || "",
      title,
      body,
      ...targetPayload,
      sound: normalized.sound,
    });
  }
  if (typeof webNotification === "function" && webNotification.permission === "granted") {
    const notice = new webNotification(title, {
      body,
      tag: event.id || undefined,
      silent: !normalized.sound,
    });
    if (onFocus) {
      notice.onclick = () => {
        globalThis.window?.focus?.();
        onFocus(targetPayload);
        notice.close?.();
      };
    }
    return { delivered: true, permission: "authorized" };
  }
  return { delivered: false, reason: "unavailable" };
}
