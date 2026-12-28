import type { Position } from "./types";

export interface RiskSnapshot {
  account?: import("./supervision").AccountState;
  accountStart?: number;
  accountPeak?: number;
  accountProblem?: string;
  asOf: string;
  lastReconcile: string;
  halted: boolean;
  canResume: boolean;
  budgetWarning?: string;
  mode: string;
  universe: string;
  locks: Record<string, string>;
  pending: {
    clientOrderId: string;
    universe?: string;
    kind: string;
    symbol: string;
    side: string;
    qty: number;
    ts: string;
    refPrice: number;
  }[];
  positions: Position[];
  spotDust?: Record<string, { qty: number; costUsdt: number }>;
  cash: number;
  equity: number;
  gross: number;
  net: number;
  reserved: number;
  peak: number;
  drawdownPct: number;
  dayStart: number;
  dailyPnL: number;
  dailyLimit: number;
}
