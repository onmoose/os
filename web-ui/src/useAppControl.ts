// Stop and Start (or Retry) for one installed app, used by the Home tile's menu
// (DASHBOARD.md # Quick menu). Start also retries a failed app: the brain runs
// the same transaction from `stopped`, `failed` and `update_failed` (#154,
// #631). The brain checks who may do it; the UI only decides who sees the menu.
import { computed } from "vue";
import { useMutation, useQueryClient } from "@tanstack/vue-query";
import { api, waitForJob, type Job } from "./api";
import { pushErrorToast } from "./toasts";

export function useAppControl(id: () => string) {
  const qc = useQueryClient();

  function invalidate() {
    qc.invalidateQueries({ queryKey: ["apps"] });
    qc.invalidateQueries({ queryKey: ["apps", id()] });
  }

  // Polls to the end and throws on a failed job, so a job-level failure (e.g.
  // the app never turns healthy) reaches onError.
  async function run(action: "stop" | "start") {
    const job = await api.post<Job>(`/apps/${id()}/${action}`);
    const done = await waitForJob(job.job_id);
    if (done.status === "failed") throw new Error(done.error?.message || "the operation failed");
  }

  const stop = useMutation({
    mutationFn: () => run("stop"),
    onError: (e: Error) => pushErrorToast(`Couldn't stop: ${e.message}`),
    onSettled: invalidate,
  });
  const start = useMutation({
    mutationFn: () => run("start"),
    onError: (e: Error) => pushErrorToast(`Couldn't start: ${e.message}`),
    onSettled: invalidate,
  });
  const busy = computed(() => stop.isPending.value || start.isPending.value);

  return { stop, start, busy };
}
