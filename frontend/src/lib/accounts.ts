import { req } from "./api.ts";

export type AccountMode = "paper" | "demo" | "live";
export type AccountProfile = {
  id: string;
  name: string;
  mode: AccountMode;
  capital: number;
  default: boolean;
  archived: boolean;
  available: boolean;
  background: boolean;
  running: boolean;
  halted: boolean;
  manuallyPaused?: boolean;
  emergencyHalted?: boolean;
  identityIssue?: string;
  openPositions: number;
  pendingOrders: number;
  activeStrategies: number;
  autoTrade?: boolean;
  reason?: string;
};

export type AccountList = {
  activeId: string;
  revision: string;
  accounts: AccountProfile[];
  controlled: boolean;
  liveAllowed: boolean;
  autoTrade: boolean;
};

export type AccountDraft = {
  name: string;
  mode: AccountMode;
  capital: number;
  apiKey?: string;
  apiSecret?: string;
  confirmLive?: boolean;
};

type Reply = { ok: boolean; message?: string };

export function accountName(value: string) {
  const name = value.trim();
  if (!name || [...name].length > 64 || /[\p{Cc}]/u.test(name)) {
    throw new Error("账户名称需为 1 至 64 个字符，不能包含控制字符。");
  }
  return name;
}

export function modeRestriction(mode: AccountMode, list: AccountList) {
  if (mode === "paper") return "";
  if (!list.controlled) return "请在「设置 → 操作授权」设置控制口令。";
  if (mode === "live" && !list.liveAllowed) return "请在「设置 → 操作授权」开启实盘准入。";
  return "";
}

export function availability(profile: AccountProfile, list: AccountList) {
  if (profile.archived) return "已归档";
  if (!profile.available) return profile.reason || "此账户当前不可用";
  return modeRestriction(profile.mode, list);
}

export function accountSummary(list: AccountList) {
  const profiles = list.accounts.filter(p => !p.archived);
  const background = profiles.filter(p => p.id !== list.activeId && p.background);
  return {
    running: profiles.filter(p => p.running).length,
    liveBackground: background.filter(p => p.running && p.mode === "live").length,
    failed: background.filter(p => !p.running || !p.available || !!p.identityIssue).length,
    paused: background.filter(p => p.running && (p.manuallyPaused || p.emergencyHalted)).length,
  };
}

export function hasExposure(p: AccountProfile) {
  return p.openPositions > 0 || p.pendingOrders > 0;
}

export function switchBlocked(current: AccountProfile | undefined, openPositions: number) {
  return !current || (!current.background && (hasExposure(current) || openPositions > 0));
}

function accountPath(id: string, action: string) {
  return "/api/accounts/" + encodeURIComponent(id) + "/" + action;
}

async function command(path: string, body: object) {
  const reply = await req<Reply>(path, {
    method: "POST", body: JSON.stringify(body), redirect: "error", cache: "no-store",
  });
  if (!reply.ok) throw new Error(reply.message || "操作未完成，请刷新核对。");
  return reply;
}

async function create(draft: AccountDraft) {
  const { mode, capital } = draft;
  const name = accountName(draft.name);
  if (!Number.isFinite(capital) || capital <= 0) throw new Error("请输入大于零的初始资金。");
  if (mode === "paper") return command("/api/accounts", { name, mode, capital });
  if (mode === "live" && !draft.confirmLive) throw new Error("请确认保存实盘账户。");
  const apiKey = draft.apiKey, apiSecret = draft.apiSecret;
  const ascii = /^[!-~]{1,512}$/;
  if (!apiKey || !apiSecret || !ascii.test(apiKey) || !ascii.test(apiSecret) || apiKey === apiSecret) {
    throw new Error("请填入不同的 API Key 和 API Secret，检查是否含空格、换行或无效字符。");
  }
  try {
    const reply = await command("/api/accounts", {
      name, mode, capital, apiKey, apiSecret, ...(mode === "live" ? { confirm: "live-create" } : {}),
    });
    // 即使上游异常回显请求，也不能把响应内容带回页面或前端日志。
    return { ok: reply.ok };
  } catch (err) {
    if (!(err instanceof Error) || err.message.includes(apiKey) || err.message.includes(apiSecret)) {
      throw new Error("账户创建失败，请核对密钥及「设置 → 操作授权」中的权限。");
    }
    throw err;
  }
}

export const accountApi = {
  list: () => req<AccountList>("/api/accounts", { cache: "no-store", redirect: "error" }),
  create,
  rename: (id: string, name: string) => command(accountPath(id, "rename"), { name: accountName(name) }),
  test: (id: string) => command(accountPath(id, "test"), {}),
  backup: () => command("/api/accounts/backup", {}),
  archive: (id: string) => command(accountPath(id, "archive"), { confirm: "archive" }),
  activate: (profile: AccountProfile, revision: string, keepLive = false) =>
    command(accountPath(profile.id, "activate"), {
      confirm: "activate-" + profile.mode, revision, ...(keepLive ? { keepLive } : {}),
    }),
  background: (profile: AccountProfile, revision: string, enabled: boolean) =>
    command(accountPath(profile.id, "background"), {
      enabled, revision, confirm: (enabled ? "background-on-" : "background-off-") + profile.mode,
    }),
  pause: (profile: AccountProfile, revision: string) =>
    command(accountPath(profile.id, "pause"), { revision, confirm: "pause-" + profile.mode }),
};
