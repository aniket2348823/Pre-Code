package main

import (
	"fmt"
	"log/slog"
	"os"

	vigilmcp "github.com/vigilagent/vigilagent/internal/mcp"
)

func main() {
	// Configuration via environment variables
	apiURL := os.Getenv("VIGILAGENT_API_URL")
	if apiURL == "" {
		apiURL = "http://localhost:8080"
	}

	apiKey := os.Getenv("VIGILAGENT_API_KEY")
	if apiKey == "" {
		fmt.Fprintln(os.Stderr, "error: VIGILAGENT_API_KEY environment variable is required")
		os.Exit(1)
	}

	// Optional: user's LLM key for BYOK automation (e.g. CI/CD pipelines)
	llmKey := os.Getenv("VIGILAGENT_LLM_KEY")

	// Optional: model/provider overrides for BYOK routing. When set, these
	// are forwarded as X-LLM-Model / X-LLM-Provider headers so the backend
	// routes to the correct LLM instead of falling back to its default.
	llmModel := os.Getenv("VIGILAGENT_LLM_MODEL")
	llmProvider := os.Getenv("VIGILAGENT_LLM_PROVIDER")

	// Optional: Secure AI Gateway URL for the provenance/audit tools
	// (verify_provenance, create_scan_attestation). When unset, those tools
	// fall back to apiURL.
	gatewayURL := os.Getenv("VIGILAGENT_GATEWAY_URL")

	// Configure logging to stderr (stdout is reserved for MCP protocol)
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelWarn,
	})))

	slog.Info("starting VigilAgent MCP server", "api_url", apiURL)

	server := vigilmcp.NewServerWithModel(apiURL, apiKey, llmKey, llmModel, llmProvider)
	if gatewayURL != "" {
		server.SetGatewayURL(gatewayURL)
	}
	if err := server.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "MCP server error: %v\n", err)
		os.Exit(1)
	}
}
