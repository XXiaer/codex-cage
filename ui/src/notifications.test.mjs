import test from "node:test";
import assert from "node:assert/strict";
import {
  buildNotificationContent,
  createNotificationDeduplicator,
  defaultNotificationPreferences,
  dispatchDesktopNotification,
  normalizeNotificationPreferences,
  shouldDeliverNotification,
} from "./notifications.mjs";

test("normalizeNotificationPreferences fills defaults and rejects invalid modes", () => {
  assert.deepEqual(normalizeNotificationPreferences(null), defaultNotificationPreferences);
  assert.deepEqual(normalizeNotificationPreferences({ turn_completion: "bogus", approval: "always", sound: false }), {
    turn_completion: "off",
    approval: "always",
    sound: false,
  });
  assert.equal(defaultNotificationPreferences.turn_completion, "off");
  assert.equal(defaultNotificationPreferences.approval, "off");
});

test("shouldDeliverNotification honors unfocused, always, and off modes", () => {
  const event = { id: "c:turn:1", kind: "turn_completed", terminal_id: "0123456789abcdef" };
  assert.equal(shouldDeliverNotification({ turn_completion: "off" }, event, { windowFocused: false, viewingTerminal: false }), false);
  assert.equal(shouldDeliverNotification({ turn_completion: "always" }, event, { windowFocused: true, viewingTerminal: true }), true);
  // In unfocused mode: suppress only when window is focused AND viewing the exact terminal.
  assert.equal(shouldDeliverNotification({ turn_completion: "unfocused" }, event, { windowFocused: true, viewingTerminal: true }), false);
  assert.equal(shouldDeliverNotification({ turn_completion: "unfocused" }, event, { windowFocused: true, viewingTerminal: false }), true);
  assert.equal(shouldDeliverNotification({ turn_completion: "unfocused" }, event, { windowFocused: false, viewingTerminal: true }), true);
  assert.equal(shouldDeliverNotification({ turn_completion: "unfocused" }, event, { windowFocused: false, viewingTerminal: false }), true);
});

test("buildNotificationContent uses generic completion copy without leaking transcript data", () => {
  const turn = buildNotificationContent({ kind: "turn_completed", workspace_name: "demo", terminal_title: "Codex 1" });
  assert.equal(turn.title, "Codex 已完成回复");
  assert.equal(turn.body, "demo · Codex 1 · 点击返回终端");

  const approval = buildNotificationContent({ kind: "approval_requested" });
  assert.equal(approval.title, "Codex 等待确认");
  assert.equal(approval.body, "终端有操作等待确认，点击返回终端");

  const switched = buildNotificationContent({ kind: "codex_auto_switch", workspace_name: "5h 已达 96%", terminal_title: "Work" });
  assert.equal(switched.title, "已自动切换 Codex 账号");
  assert.equal(switched.body, "5h 已达 96% · 已切换至「Work」");

  const alert = buildNotificationContent({ kind: "codex_quota_alert", workspace_name: "7d 已达 95%", terminal_title: "Backup" });
  assert.equal(alert.title, "Codex 额度已达阈值");
  assert.equal(alert.body, "7d 已达 95% · 建议切换至「Backup」");

  const update = buildNotificationContent({ kind: "codex_update_available", terminal_title: "1.2.3" });
  assert.equal(update.title, "发现 Codex 新版本");
  assert.equal(update.body, "可更新至 1.2.3，点击前往账号管理");
});

test("codex account notifications honor user switches, focus state, and forward kind", async () => {
  const event = { id: "codex:1", kind: "codex_auto_switch", terminal_title: "Backup", workspace_name: "5h 已达 95%" };
  assert.equal(shouldDeliverNotification({ turn_completion: "off", approval: "off" }, event, { windowFocused: false, viewingCodexAccounts: false }), false);
  assert.equal(shouldDeliverNotification({ turn_completion: "unfocused", approval: "off" }, event, { windowFocused: true, viewingCodexAccounts: true }), false);
  assert.equal(shouldDeliverNotification({ turn_completion: "unfocused", approval: "off" }, event, { windowFocused: true, viewingCodexAccounts: false }), true);
  assert.equal(shouldDeliverNotification({ turn_completion: "always", approval: "off" }, event, { windowFocused: true, viewingCodexAccounts: true }), true);

  const calls = [];
  const res = await dispatchDesktopNotification(
    { id: "codex:update:1", kind: "codex_update_available", terminal_title: "1.2.3" },
    {
      prefs: { turn_completion: "unfocused", approval: "off", sound: true },
      viewState: { windowFocused: false, viewingCodexAccounts: false },
      nativeAvailable: () => true,
      native: async (action, payload) => {
        calls.push({ action, payload });
        return { delivered: true, permission: "authorized" };
      },
      connectionId: "local",
    },
  );
  assert.equal(res.delivered, true);
  assert.equal(calls[0].payload.kind, "codex_update_available");
  assert.equal(calls[0].payload.title, "发现 Codex 新版本");
});

test("dispatchDesktopNotification sends once per event id and passes sound and terminal target", async () => {
  const calls = [];
  const dedup = createNotificationDeduplicator();
  const event = { id: "c:turn:2", kind: "turn_completed", terminal_id: "0123456789abcdef", terminal_title: "Codex 1" };
  const opts = {
    prefs: { turn_completion: "unfocused", approval: "unfocused", sound: false },
    viewState: { windowFocused: false, viewingTerminal: true },
    nativeAvailable: () => true,
    native: async (action, payload) => {
      calls.push({ action, payload });
      return { delivered: true, permission: "authorized" };
    },
    connectionId: "local",
    dedup,
  };
  const first = await dispatchDesktopNotification(event, opts);
  const second = await dispatchDesktopNotification(event, opts);
  assert.equal(first.delivered, true);
  assert.equal(second.delivered, false);
  assert.equal(second.reason, "duplicate");
  assert.equal(calls.length, 1);
  assert.equal(calls[0].action, "showNotification");
  assert.equal(calls[0].payload.kind, "turn_completed");
  assert.equal(calls[0].payload.terminal_id, "0123456789abcdef");
  assert.equal(calls[0].payload.connection_id, "local");
  assert.equal(calls[0].payload.sound, false);
});
