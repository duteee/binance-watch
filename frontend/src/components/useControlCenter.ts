import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api, APIError } from "../lib/api";
import { useStore } from "../lib/store";
import { clientLog } from "../lib/logger";
import { prepareSettings, scopeOf, type EditorPage, type Inputs, type SettingKey, type Scope } from "../lib/settings";
import type { AppConfig } from "../lib/types";

export type CenterPage = EditorPage | "overview" | "access" | "drills" | "worker" | "appearance" | "notifications";
export function isSettings(page: CenterPage | null) {
  return page === "market" || page === "scanner" || page === "radar" || page === "subscriptions" || page === "appearance" || page === "notifications" || page === "access";
}
type Draft = { base: AppConfig; page: EditorPage; lastKey: SettingKey; inputs: Inputs; revision?: string };
type Route = { page: CenterPage | null; focus?: SettingKey; initial?: boolean };

export function useControlCenter() {
  const qc = useQueryClient();
  const revision = useStore(s => s.status?.accountRevision);
  const mode = useStore(s => s.status?.execMode);
  const pair = useStore(s => s.status?.pairMode === "live");
  const [route, setRoute] = useState<Route>(() => ({ page: location.hash === "#risk" ? "overview" : null, initial: true }));
  const [leave, setLeave] = useState<Route>();
  const [draft, setDraft] = useState<Draft>();
  const [review, setReview] = useState(false);
  const [message, setMessage] = useState("");
  const page = route.page === "overview" && pair && route.initial ? "worker" : route.page;
  const cfg = useQuery({
    queryKey: ["config"], queryFn: api.config, enabled: !!page && !!mode,
    refetchInterval: 5000, retry: false,
  });

  const scope: Scope = draft ? scopeOf(draft.page) : isSettings(page) ? "shared" : "account";
  const base = draft?.base ?? cfg.data;
  const prepared = draft && prepareSettings(draft.base, scope, draft.inputs);
  const dirty = !!prepared && (!prepared.valid || prepared.changes.length > 0);
  const save = useMutation({
    retry: false,
    mutationFn: async (edit: Draft) => {
      const current = useStore.getState();
      const latest = qc.getQueryState<AppConfig>(["config"]);
      if (current.accountChanging || !current.status || current.status.accountRevision !== edit.revision ||
          current.status.execMode !== edit.base.execution.mode || latest?.status !== "success" ||
          !edit.base.settingsETag || latest.data?.settingsETag !== edit.base.settingsETag)
        throw Error("账户或设置版本已变化，请重新核对。");
      const result = prepareSettings(edit.base, scopeOf(edit.page), edit.inputs);
      if (!result.valid || !result.changes.length) throw Error("请先核对修改项。");
      return api.putConfig(result.next);
    },
    onSuccess(saved, edit) {
      if (useStore.getState().accountChanging) return;
      qc.setQueryData(["config"], saved);
      if (scopeOf(edit.page) === "shared")
        void qc.invalidateQueries({ queryKey: ["market-subscriptions"] });
      setDraft(undefined);
      const text = scopeOf(edit.page) === "shared" ? "共享行情设置已保存并热更新" : "当前账户风控与执行设置已保存并热更新";
      setMessage(text);
      clientLog("INFO", "config", text);
    },
    onSettled() {
      setReview(false);
      void qc.invalidateQueries({ queryKey: ["config"] });
      void qc.invalidateQueries({ queryKey: ["risk"] });
    },
  });
  const stale = !!draft && (cfg.isError || draft.revision !== revision || draft.base.execution.mode !== mode ||
    !draft.base.settingsETag || draft.base.settingsETag !== cfg.data?.settingsETag ||
    save.error instanceof APIError && save.error.status === 412);
  function discard() {
    setDraft(undefined);
    setReview(false);
    setMessage("");
    save.reset();
  }
  function open(next: CenterPage | null, focus?: SettingKey) {
    if (save.isPending) return;
    const destination = { page: next, focus };
    // Authorization can be needed after either editor receives a 403.
    const outside = !next || next === "notifications" || next !== "access" && isSettings(next) !== (scope === "shared");
    if (dirty && outside) { setLeave(destination); return; }
    if (outside || !dirty) discard();
    setRoute(destination);
  }
  return {
    page, route, scope, base, latest: cfg.data, draft, dirty, prepared, review, setReview, message,
    stale, saveError: save.error, needsToken: save.error instanceof APIError && save.error.status === 403,
    saving: save.isPending, leave,
    loading: !cfg.data && cfg.isPending, error: cfg.error, refresh: cfg.refetch,
    open, discard, openRisk: () => open(!mode ? "access" : pair ? "worker" : "overview"),
    showReceipt: () => setRoute({ page: "overview" }),
    resolveLeave(confirm: boolean) {
      if (confirm && leave) { discard(); setRoute(leave); }
      setLeave(undefined);
    },
    change(editPage: EditorPage, key: SettingKey, value: string) {
      if (!base || save.isPending || stale) return;
      setMessage("");
      setDraft({ base, page: editPage, lastKey: key, revision, inputs: { ...draft?.inputs, [key]: value } });
    },
    submit() {
      if (review && dirty && draft && prepared?.valid && !stale && !save.isPending) save.mutate(draft);
    },
  };
}
export type ControlCenter = ReturnType<typeof useControlCenter>;
