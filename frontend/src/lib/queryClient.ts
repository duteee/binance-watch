import { QueryClient } from "@tanstack/react-query";

export function createTerminalClient() {
  return new QueryClient({
    defaultOptions: {
      queries: { refetchOnWindowFocus: false, retry: 1 },
      // 离线时立即尝试本机后端，无法送达就报错。禁止把已确认的交易排队到恢复联网后执行。
      mutations: { networkMode: "always", retry: false },
    },
  });
}
