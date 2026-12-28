import { req } from "./api";

export type Subscription = {
  name: string;
  enabled: boolean;
  channels: string[];
  events: string[];
  symbols?: string[];
  strategies?: string[];
  ruleIds?: string[];
  markets?: string[];
  sides?: string[];
  actions?: string[];
  modes?: string[];
  cooldownSeconds?: number;
  template?: string;
};
export type Channel = {
  id: string; name: string;
  managed?: { version: number; remoteId: string; address: string; customCA: boolean };
};
export type Delivery = {
  id: number; kind: string; channel: string; state: string; code?: string;
  createdAt: number; updatedAt: number; attempts: number; message: string; receipt?: string;
};
export type NotificationsView = {
  version: number;
  account: string;
  rules: Subscription[];
  channels: Channel[];
  events: { kind: string; title: string }[];
  fields: string[];
  recent: Delivery[];
  dropped: number;
  suppressed: number;
  // Older servers only report dropped and suppressed.
  reliability?: {
    buffered: number;
    staged: number;
    recovered: number;
    retries: number;
    degraded: boolean;
    overflow: number;
  };
  warning?: string;
};

export const notifications = {
  saveChannel: (input: { id?: string; version: number; name: string; remoteId: string; address: string; token: string; certificate: string; clearCA: boolean }) =>
    req("/api/notifications/channel", { method: "PUT", body: JSON.stringify(input) }),
  deleteChannel: (ch: Channel) => req("/api/notifications/channel", {
    method: "DELETE", body: JSON.stringify({ id: ch.id, version: ch.managed?.version, confirm: ch.id }),
  }),
  read: (signal: AbortSignal) => req<NotificationsView>("/api/notifications", { signal }),
  save: (version: number, rules: Subscription[]) => req<{ version: number }>("/api/notifications", {
    method: "PUT", body: JSON.stringify({ version, rules }),
  }),
  test: (channel: string) => req<{ state: string }>("/api/notifications/test", {
    method: "POST", body: JSON.stringify({ channel, confirm: channel }),
  }),
};

export const eventGroups = [
  ["strategy", "策略扫描"], ["order", "委托动作"], ["trade", "成交与结算"],
  ["risk", "账户风控"], ["market", "行情健康"],
] as const;

export function preset(index: number, channel?: string): Subscription {
  const base = { enabled: true, channels: channel ? [channel] : [] };
  if (index === 1) return { ...base, name: "开始卖出", events: ["order.submitting"], sides: ["SELL"] };
  if (index === 2) return { ...base, name: "委托与风控异常", events: [
    "order.rejected", "order.unknown", "strategy.exit_failed", "risk.halted", "risk.emergency", "risk.warning",
  ] };
  return { ...base, name: "入场提醒", events: ["strategy.entry"] };
}
export const words = (text: string) => [...new Set(text.split(/[\s,，]+/).filter(Boolean))];

// Rule IDs are literal strategy identifiers. CSV quoting preserves embedded
// commas and quotes when editing a subscription created through the API.
export const formatRuleIds = (ids: string[] = []) => ids.map(id =>
  /[",，]/.test(id) || id !== id.trim() ? `"${id.replaceAll('"', '""')}"` : id
).join(", ");

export function parseRuleIds(text: string): string[] | null {
  if (!text.trim()) return [];
  const ids = new Set<string>();
  const field = /\s*"((?:[^"]|"")*)"\s*|([^",，]+)/y;
  for (;;) {
    const match = field.exec(text);
    if (!match) return null;
    const id = match[1] === undefined ? match[2].trim() : match[1].replaceAll('""', '"');
    if (!id.trim()) return null;
    ids.add(id);
    if (field.lastIndex === text.length) return [...ids];
    if (!",，".includes(text[field.lastIndex])) return null;
    field.lastIndex++;
  }
}

export const toggle = (items: string[], value: string) =>
  items.includes(value) ? items.filter(item => item !== value) : [...items, value];
export const states: Record<string, string> = {
  queued: "本地排队", retrying: "等待重试", accepted: "采风已受理", sent: "已送达",
  failed: "失败", cancelled: "已取消", expired: "已过期", unconfirmed: "回执待核对",
};
export const reasons: Record<string, string> = {
  http_401: "渠道令牌无效", http_409: "渠道停用或消息冲突", http_429: "渠道限流",
  http_404: "回执不存在", connection: "连接或证书校验失败", invalid_text: "内容为空或过长",
  invalid_response: "回执格式不匹配", invalid_status: "回执状态未知", channel_failed: "渠道投递失败",
  channel_cancelled: "采风取消投递", subscription_changed: "渠道或订阅已变更", expired: "超过投递期限",
};
