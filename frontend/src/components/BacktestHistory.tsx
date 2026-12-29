import { useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { History } from "lucide-react";
import { api, type BacktestJob } from "../lib/api";
import { useStore } from "../lib/store";
import { Button } from "./ui/button";
import { Dialog } from "./ui/dialog";
import { download, EventTradeTimes, PortfolioReport } from "./PortfolioReport";
import { ExecutionSummary } from "./ReplaySettings";

const states: Record<BacktestJob["state"], string> = {
  running: "运行中", completed: "已完成", cancelled: "已取消", failed: "失败", uncached: "已完成，结果过大未缓存",
};

export function BacktestHistory() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button size="sm" variant="ghost" aria-haspopup="dialog" onClick={() => setOpen(true)}>
        <History size={13} /> 回测记录
      </Button>
      <Dialog open={open} title="回测记录" onClose={() => setOpen(false)} widthClass="w-[780px]">
        <Records />
      </Dialog>
    </>
  );
}

function Records() {
  const accountName = useStore(s => s.status?.accountName);
  const jobs = useQuery({
    queryKey: ["backtestJobs"], queryFn: api.backtestJobs,
    retry: false, gcTime: 0, refetchInterval: 2500,
  });
  const cancel = useMutation({ mutationFn: api.cancelBacktest, onSettled: () => jobs.refetch(), retry: false });
  const report = useMutation({ mutationFn: api.backtestResult, retry: false, gcTime: 0 });
  const error = jobs.error ?? cancel.error ?? report.error;
  const result = report.data;
  return (
    <div className="text-xs space-y-3 [overflow-wrap:anywhere]">
      <p className="text-muted">关闭网页后，已受理的草稿和组合回测继续运行。
        {accountName
          ? <>账户「{accountName}」的回测记录保存在 SQLite 中，重启后仍可查看。每个账户最多保留最近 8 项已结束任务，共 64 MiB。</>
          : "最多保留最近 8 项已结束任务，共 64 MiB。重要结果请及时导出。"}
      </p>
      {error && <p role="alert" className="text-danger">{error.message}</p>}
      {jobs.isPending && <p>正在读取回测记录…</p>}
      {!jobs.data?.length && jobs.isSuccess && <p className="text-muted">暂无回测记录。</p>}
      {jobs.data?.map(job => (
        <div key={job.id} className="flex flex-wrap gap-2 items-center border-t border-line pt-2">
          <div className="min-w-0 flex-1">
            <div>{job.name} · {job.portfolio ? "组合" : job.symbol} · {job.interval}</div>
            <div className="text-muted mt-1">{job.universe} · {new Date(job.startedAt).toLocaleString()}</div>
            {job.state === "failed" && <p className="text-danger">{job.error}</p>}
          </div>
          <span className="text-muted">{states[job.state]}</span>
          {job.state === "running" && <Button size="sm" variant="outline" disabled={cancel.isPending}
            onClick={() => cancel.mutate(job.id)}>取消</Button>}
          {job.state === "completed" && <Button size="sm" variant="outline" disabled={report.isPending}
            onClick={() => report.mutate(job.id)}>{report.variables === job.id && report.isPending ? "读取中…" : "查看结果"}</Button>}
        </div>
      ))}
      {result && ("symbols" in result ? <PortfolioReport key={report.variables} result={result} /> :
        <section className="bg-panel2 p-3 space-y-2">
          <div>{result.symbol} · {result.interval} · {result.bars} 根 · {result.metrics.tradeCount} 笔交易</div>
          <div>总收益 {result.metrics.totalReturnPct.toFixed(2)}%　最大回撤 {result.metrics.maxDrawdownPct.toFixed(2)}%　胜率 {result.metrics.winRatePct.toFixed(2)}%</div>
          {result.warnings?.map((msg, i) => <p className="text-warn" key={i}>{msg}</p>)}
          <ExecutionSummary result={result} />
          <EventTradeTimes trades={result.trades} />
          <Button size="sm" variant="outline" onClick={() => download("backtest-" + report.variables, result)}>下载完整结果</Button>
        </section>)}
    </div>
  );
}
