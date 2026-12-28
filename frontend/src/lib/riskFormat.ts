import type { HealthLevel } from "./types";

export function healthColor(level?: HealthLevel, normal = "text-body") {
  return level === "critical" ? "text-danger" : level === "warning" ? "text-warn" : normal;
}

export const money = (n: number) =>
  n.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 });
export const signed = (n: number) => (n > 0 ? "rd-up" : n < 0 ? "rd-down" : "");
