import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { api, APIError, type CloseAllResult } from "../lib/api";
import { useStore } from "../lib/store";
import type { RiskSnapshot } from "../lib/risk";
import type { Status } from "../lib/types";

type Action = "halt" | "resume" | "close";
type Request = { kind: Action; target: Status };
type Receipt = { text: string; problem: boolean };
export const pauseNotice = "暂停新增开仓，继续管理已有持仓。尝试撤销策略开仓余单，手动挂单仍可能成交。";

function fresh(risk: RiskSnapshot | undefined, updated: number, now: number) {
  return !!risk && now - updated <= 8000 && Math.abs(now - Date.parse(risk.asOf)) <= 8000;
}

function sameAccount(target: Status) {
  const { status, accountChanging } = useStore.getState();
  return !accountChanging && status && status.accountId === target.accountId &&
    status.accountRevision === target.accountRevision && status.execMode === target.execMode &&
    status.pairMode === target.pairMode;
}

function closeReceipt(result: CloseAllResult, message?: string): Receipt {
  const { closed, risk } = result;
  const problem = Boolean(message || risk.positions.length || risk.pending.length || risk.locks.storage);
  const title = message || (problem ? "退出后仍需核对" : "已停开并退出受管持仓");
  return {
    text: title + "。完整平仓 " + closed + " 笔，剩余 " + risk.positions.length +
      " 仓，未决 " + risk.pending.length + " 单。" + (problem ? "请核对原委托和剩余仓位，不要重复提交。" : ""),
    problem,
  };
}

// Keep the mutations mounted when the user leaves the overview. The shortcuts
// and the overview must never race through separate confirmation/receipt paths.
export function useRiskActions(visible: boolean, showReceipt: () => void) {
  const qc = useQueryClient();
  const accountName = useStore(s => s.status?.accountName);
  const [request, setRequest] = useState<Request | null>(null);
  const [receipt, setReceipt] = useState<Receipt>();
  const [now, setNow] = useState(Date.now);
  const q = useQuery({
    queryKey: ["risk"], queryFn: api.risk, enabled: visible,
    refetchInterval: visible ? 2000 : false, retry: false,
  });
  useEffect(() => {
    if (!visible) return;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [visible]);

  const canResume = (target: Status) => {
    const current = qc.getQueryState<RiskSnapshot>(["risk"]);
    return current?.status === "success" && !!current.data?.canResume && current.data.halted &&
      current.data.mode === target.execMode && fresh(current.data, current.dataUpdatedAt, Date.now());
  };
  const action = useMutation({
    retry: false,
    mutationFn: async ({ kind, target }: Request): Promise<Receipt> => {
      if (!sameAccount(target) || useStore.getState().status?.accountName !== target.accountName)
        throw Error("账户或交易环境已变化，请重新核对。");
      if (kind === "resume" && !canResume(target)) throw Error("当前无法恢复，请刷新风险快照后重新核对。");
      if (kind === "close") {
        if (target.pairMode === "live" || target.execMode === "off") throw Error("当前环境不允许普通全平。");
        let result: CloseAllResult;
        let problem: string | undefined;
        try {
          result = await api.closeAll(target.execMode);
        } catch (e) {
          if (!(e instanceof APIError && e.closeResult)) throw e;
          result = e.closeResult;
          problem = e.message;
        }
        if (sameAccount(target)) qc.setQueryData(["risk"], result.risk);
        return closeReceipt(result, problem);
      }
      const next = await api.killswitch(kind === "halt", target.execMode);
      if (sameAccount(target)) useStore.getState().setStatus(next);
      return { text: kind === "halt" ? "已暂停开仓，已有持仓继续管理。"
        : next.halted ? "仍有开仓限制，请重新核对。" : target.emergencyHalted ? "已解除紧急退出停开。" : "已解除人工暂停。",
        problem: kind === "resume" && next.halted };
    },
    onSettled: (result, error, { target }) => {
      setRequest(null);
      if (!sameAccount(target)) return;
      setReceipt(result ?? { problem: true, text: (error?.message || "未取得操作回执") +
        " 请先核对停开状态、原委托与持仓，不要重复提交。" });
      showReceipt();
      for (const key of ["risk", "accounts", "trading"]) void qc.invalidateQueries({ queryKey: [key] });
    },
  });

  return {
    data: q.data, error: q.error, stale: q.isError || !fresh(q.data, q.dataUpdatedAt, now),
    receipt, dismiss: () => setReceipt(undefined),
    pending: action.isPending, request,
    ask(kind: Action) {
      const target = useStore.getState().status;
      if (target && !action.isPending && !request) setRequest({ kind, target });
    },
    blocked: action.isPending || !!request && (!sameAccount(request.target) ||
      request.target.accountName !== accountName ||
      (request.kind === "resume" && !canResume(request.target))),
    cancel() { if (!action.isPending) setRequest(null); },
    submit() { if (request && !action.isPending) action.mutate(request); },
  };
}
export type RiskActions = ReturnType<typeof useRiskActions>;
