package mcp

import "sort"

// Catalog is the list of known plugins installable with `kite plugin add <name>`.
// Each entry runs a public MCP server; Kite adds permissions and secret wiring.
var Catalog = map[string]Manifest{
	"github": {
		Name: "github", Version: "1.0.0", Description: "GitHub issues, pull requests and repositories (official github-mcp-server)",
		Command:     "docker",
		Args:        []string{"run", "-i", "--rm", "-e", "GITHUB_PERSONAL_ACCESS_TOKEN", "ghcr.io/github/github-mcp-server:v2.3.0"},
		Env:         map[string]string{"GITHUB_PERSONAL_ACCESS_TOKEN": "secret:github_token"},
		Permissions: []string{"network", "secrets:github_token"},
		ReadOnlyTools: []string{"get_me", "get_issue", "list_issues", "search_issues", "get_pull_request", "list_pull_requests",
			"get_file_contents", "search_repositories", "search_code", "list_commits", "list_branches", "get_pull_request_diff",
			"get_pull_request_files", "get_pull_request_status"},
		Resources: []string{"repos", "issues"},
		Setup:     "Needs Docker and a token: kite secrets set github_token",
	},
	"filesystem": {
		Name: "filesystem", Version: "1.0.0", Description: "Reference MCP filesystem server scoped to the workspace",
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-filesystem@2.4.3", "{workspace}"},
		Permissions: []string{"write"},
		ReadOnlyTools: []string{"read_file", "read_text_file", "read_media_file", "read_multiple_files", "list_directory",
			"list_directory_with_sizes", "directory_tree", "search_files", "get_file_info", "list_allowed_directories"},
		Setup: "Needs Node.js (npx).",
	},
	"fetch": {
		Name: "fetch", Version: "1.0.0", Description: "Fetch web pages as markdown (mcp-server-fetch)",
		Command: "uvx", Args: []string{"mcp-server-fetch@2026.12.11"},
		Permissions: []string{"network"}, ReadOnlyTools: []string{"fetch"},
		Setup: "Needs uv (uvx). Kite also has a built-in `fetch` tool.",
	},
	"browser": {
		Name: "browser", Version: "1.0.0", Description: "Browser automation with Playwright (@playwright/mcp)",
		Command: "npx", Args: []string{"-y", "@playwright/mcp@0.0.87", "--headless"},
		Permissions:   []string{"network"},
		ReadOnlyTools: []string{"browser_snapshot", "browser_take_screenshot", "browser_console_messages", "browser_network_requests"},
		Setup:         "Needs Node.js (npx); downloads a browser on first use.",
	},
	"git": {
		Name: "git", Version: "1.0.0", Description: "Git repository operations (mcp-server-git)",
		Command: "uvx", Args: []string{"mcp-server-git@2026.12.11", "--repository", "{workspace}"},
		ReadOnlyTools: []string{"git_status", "git_diff_unstaged", "git_diff_staged", "git_diff", "git_log", "git_show", "git_branch"},
		Setup:         "Needs uv (uvx).",
	},
	"sqlite": {
		Name: "sqlite", Version: "1.0.0", Description: "Query a SQLite database in the workspace (mcp-server-sqlite)",
		Command: "uvx", Args: []string{"mcp-server-sqlite@2025.4.25", "--db-path", "{workspace}/data.db"},
		Permissions:   []string{"write"},
		ReadOnlyTools: []string{"read_query", "list_tables", "describe_table"},
		Setup:         "Needs uv (uvx). Edit args in the manifest to point at your database file.",
	},
	"postgres": {
		Name: "postgres", Version: "1.0.0", Description: "Read-only PostgreSQL access",
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-postgres@0.6.2", "${POSTGRES_URL}"},
		Env:         map[string]string{"POSTGRES_URL": "secret:postgres_url"},
		Permissions: []string{"network", "secrets:postgres_url"}, ReadOnlyTools: []string{"query"},
		Setup: "Needs Node.js and a connection string: kite secrets set postgres_url.",
	},
	"slack": {
		Name: "slack", Version: "1.0.0", Description: "Slack channels and messages",
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-slack@2025.4.25"},
		Env:           map[string]string{"SLACK_BOT_TOKEN": "secret:slack_bot_token", "SLACK_TEAM_ID": "secret:slack_team_id"},
		Permissions:   []string{"network", "secrets:slack_bot_token", "secrets:slack_team_id"},
		ReadOnlyTools: []string{"slack_list_channels", "slack_get_channel_history", "slack_get_thread_replies", "slack_get_users", "slack_get_user_profile"},
		Setup:         "Needs Node.js and secrets: kite secrets set slack_bot_token; kite secrets set slack_team_id",
	},
	"notion": {
		Name: "notion", Version: "1.0.0", Description: "Notion pages and databases (official Notion MCP server)",
		Command: "npx", Args: []string{"-y", "@notionhq/notion-mcp-server@2.6.2"},
		Env:         map[string]string{"NOTION_TOKEN": "secret:notion_token"},
		Permissions: []string{"network", "secrets:notion_token"},
		Setup:       "Needs Node.js and an integration token: kite secrets set notion_token",
	},
	"linear": {
		Name: "linear", Version: "1.0.0", Description: "Linear issues via Linear's remote MCP server (OAuth in browser)",
		Command: "npx", Args: []string{"-y", "mcp-remote@0.18.1", "https://mcp.linear.app/sse"},
		Permissions: []string{"network"},
		Setup:       "Needs Node.js; opens a browser for Linear OAuth on first run.",
	},
	"memory": {
		Name: "memory", Version: "1.0.0", Description: "Knowledge-graph memory kept in a local file (@modelcontextprotocol/server-memory)",
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-memory@2.2.3"},
		Env:           map[string]string{"MEMORY_FILE_PATH": "{workspace}/.kite-memory.jsonl"},
		Permissions:   []string{"write"},
		ReadOnlyTools: []string{"read_graph", "search_nodes", "open_nodes"},
		Setup:         "Needs Node.js (npx). The graph is stored in .kite-memory.jsonl in the workspace.",
	},
	"thinking": {
		Name: "thinking", Version: "1.0.0", Description: "Step-by-step structured thinking (@modelcontextprotocol/server-sequential-thinking)",
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-sequential-thinking@2.2.1"},
		ReadOnlyTools: []string{"sequentialthinking"},
		Setup:         "Needs Node.js (npx). No network, no secrets.",
	},
	"time": {
		Name: "time", Version: "1.0.0", Description: "Current time and time-zone conversion (mcp-server-time)",
		Command: "uvx", Args: []string{"mcp-server-time@2026.12.5"},
		ReadOnlyTools: []string{"get_current_time", "convert_time"},
		Setup:         "Needs uv (uvx).",
	},
	"brave-search": {
		Name: "brave-search", Version: "1.0.0", Description: "Web search with the Brave Search API (@brave/brave-search-mcp-server)",
		Command: "npx", Args: []string{"-y", "@brave/brave-search-mcp-server@2.2.0"},
		Env:         map[string]string{"BRAVE_API_KEY": "secret:brave_api_key"},
		Permissions: []string{"network", "secrets:brave_api_key"},
		Setup:       "Needs Node.js and an API key: kite secrets set brave_api_key",
	},
	"tavily": {
		Name: "tavily", Version: "1.0.0", Description: "Web search and page extraction with Tavily (tavily-mcp)",
		Command: "npx", Args: []string{"-y", "tavily-mcp@0.2.22"},
		Env:         map[string]string{"TAVILY_API_KEY": "secret:tavily_api_key"},
		Permissions: []string{"network", "secrets:tavily_api_key"},
		Setup:       "Needs Node.js and an API key: kite secrets set tavily_api_key",
	},
	"firecrawl": {
		Name: "firecrawl", Version: "1.0.0", Description: "Scrape and crawl websites with Firecrawl (firecrawl-mcp)",
		Command: "npx", Args: []string{"-y", "firecrawl-mcp@3.43.1"},
		Env:         map[string]string{"FIRECRAWL_API_KEY": "secret:firecrawl_api_key"},
		Permissions: []string{"network", "secrets:firecrawl_api_key"},
		Setup:       "Needs Node.js and an API key: kite secrets set firecrawl_api_key",
	},
	"context7": {
		Name: "context7", Version: "1.0.0", Description: "Up-to-date library documentation (@upstash/context7-mcp)",
		Command: "npx", Args: []string{"-y", "@upstash/context7-mcp@4.9.9"},
		Permissions:   []string{"network"},
		ReadOnlyTools: []string{"resolve-library-id", "query-docs", "get-library-docs"},
		Setup:         "Needs Node.js (npx). Works without a key at a lower rate limit.",
	},
	"gitlab": {
		Name: "gitlab", Version: "1.0.0", Description: "GitLab projects, issues and merge requests (@modelcontextprotocol/server-gitlab)",
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-gitlab@2025.4.25"},
		Env:         map[string]string{"GITLAB_PERSONAL_ACCESS_TOKEN": "secret:gitlab_token"},
		Permissions: []string{"network", "secrets:gitlab_token"},
		Resources:   []string{"repos", "issues"},
		Setup:       "Needs Node.js and a token: kite secrets set gitlab_token. For a self-hosted GitLab add GITLAB_API_URL to env in the manifest.",
	},
	"stripe": {
		Name: "stripe", Version: "1.0.0", Description: "Stripe customers, products and payments (official @stripe/mcp)",
		Command: "npx", Args: []string{"-y", "@stripe/mcp@0.3.4"},
		Env:         map[string]string{"STRIPE_SECRET_KEY": "secret:stripe_secret_key"},
		Permissions: []string{"network", "secrets:stripe_secret_key"},
		Setup:       "Needs Node.js and a key: kite secrets set stripe_secret_key. Use a restricted or test-mode key.",
	},
	"figma": {
		Name: "figma", Version: "1.0.0", Description: "Read Figma files and layout data (figma-developer-mcp)",
		Command: "npx", Args: []string{"-y", "figma-developer-mcp@0.13.2", "--stdio"},
		Env:         map[string]string{"FIGMA_API_KEY": "secret:figma_api_key"},
		Permissions: []string{"network", "secrets:figma_api_key"},
		Setup:       "Needs Node.js and a personal access token: kite secrets set figma_api_key",
	},
	"mongodb": {
		Name: "mongodb", Version: "1.0.0", Description: "Read-only MongoDB access (official mongodb-mcp-server)",
		Command: "npx", Args: []string{"-y", "mongodb-mcp-server@3.5.0", "--readOnly"},
		Env:         map[string]string{"MDB_MCP_CONNECTION_STRING": "secret:mongodb_url"},
		Permissions: []string{"network", "secrets:mongodb_url"},
		Setup:       "Needs Node.js and a connection string: kite secrets set mongodb_url. Remove --readOnly in the manifest to allow writes.",
	},
	"redis": {
		Name: "redis", Version: "1.0.0", Description: "Redis keys: get, set, list, delete (@modelcontextprotocol/server-redis)",
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-redis@2025.4.25", "${REDIS_URL}"},
		Env:         map[string]string{"REDIS_URL": "secret:redis_url"},
		Permissions: []string{"network", "secrets:redis_url"}, ReadOnlyTools: []string{"get", "list"},
		Setup: "Needs Node.js and a URL such as redis://localhost:6379: kite secrets set redis_url",
	},
	"kubernetes": {
		Name: "kubernetes", Version: "1.0.0", Description: "Kubernetes through your kubeconfig, non-destructive tools only (mcp-server-kubernetes)",
		Command: "npx", Args: []string{"-y", "mcp-server-kubernetes@4.2.5"},
		Env:           map[string]string{"ALLOW_ONLY_NON_DESTRUCTIVE_TOOLS": "true"},
		Permissions:   []string{"network"},
		ReadOnlyTools: []string{"kubectl_get", "kubectl_describe", "kubectl_logs"},
		Setup:         "Needs Node.js, kubectl and a working kubeconfig. Delete-type tools are switched off; edit env in the manifest to change that.",
	},
}

// CatalogNames returns catalog entries sorted.
func CatalogNames() []string {
	out := make([]string, 0, len(Catalog))
	for k := range Catalog {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
