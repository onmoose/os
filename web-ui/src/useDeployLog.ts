// useDeployLog reads the log of one deploy of a built app (#727,
// BRAIN_UI_PROTOCOL.md # Deploys of a built app). The brain sends what is there,
// then new lines until the deploy ends, then one `end` event. EventSource
// reconnects on a drop and resends Last-Event-ID, and the brain goes on from
// there, so what arrives is only ever added.
import { onUnmounted, ref, watch, type Ref } from "vue";

export function useDeployLog(id: Ref<string>, number: Ref<number | null>) {
  const text = ref("");
  let es: EventSource | null = null;

  function close() {
    es?.close();
    es = null;
  }

  watch(
    [id, number],
    ([app, n]) => {
      close();
      text.value = "";
      if (!n) return;
      es = new EventSource(`/api/v1/apps/${encodeURIComponent(app)}/deploys/${n}/log`, { withCredentials: true });
      es.onmessage = (e) => {
        text.value += (JSON.parse(e.data) as { text: string }).text;
      };
      es.addEventListener("end", close);
    },
    { immediate: true },
  );
  onUnmounted(close);

  return { text };
}
