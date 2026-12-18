package main

import (
	"encoding/json"
	"log/slog"
	"os"
)

// loadDevAIProviders reads MOOSE_DEV_AI_PROVIDERS, a JSON list of AI providers
// in the published ai_providers shape that the catalog puts in front of the
// providers it syncs. make dev HOSTED=1 sets it when a local control plane is
// in use, so moose's AI can be picked before the published catalog lists it. A
// box never sets it. A file that cannot be read is logged and ignored: the dev
// loop must not stop over it.
func loadDevAIProviders(path string) json.RawMessage {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		slog.Warn("dev: read MOOSE_DEV_AI_PROVIDERS failed; no extra AI providers", "src", path, "err", err)
		return nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(b, &list); err != nil {
		slog.Warn("dev: MOOSE_DEV_AI_PROVIDERS is not a JSON list; no extra AI providers", "src", path, "err", err)
		return nil
	}
	slog.Warn("dev: extra AI providers are put in front of the catalog's (MOOSE_DEV_AI_PROVIDERS)", "src", path, "count", len(list))
	return b
}
