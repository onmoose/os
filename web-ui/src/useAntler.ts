// Antler on this box (the API and the code say moose): one shared read of
// GET /ai-services/moose, which says whether the box-level account exists,
// whether the box needs a plan first, and where the owner gets one. The
// Settings screens, the app AI picker and the install flow all read the same
// query, so one answer serves them.
import { useQuery } from "@tanstack/vue-query";
import { computed } from "vue";
import { api, type MooseAI } from "./api";

// The query key is shared with the Antler section of Settings → AI services.
export const MOOSE_AI_KEY = ["moose-ai"];

export function useMooseAI() {
  const query = useQuery({
    queryKey: MOOSE_AI_KEY,
    queryFn: () => api.get<MooseAI>("/ai-services/moose"),
    // A box without moose answers with empty fields; a failed read is not an
    // error for the pages that use it, they just do not offer Antler.
    retry: 1,
  });
  return { query, moose: computed(() => query.data.value) };
}
