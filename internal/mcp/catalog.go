package mcp

import "sort"

// Catalog is the list of known plugins installable with `kite plugin add <name>`.
// Each entry runs a public MCP server; Kite adds permissions and secret wiring.
var Catalog = map[string]Manifest{
	"github": {
		Name: "github", Version: "1.0.0", Description: "GitHub issues, pull requests and repositories (official github-mcp-server)",
		Command:     "docker",
		Args:        []string{"run", "-i", "--rm", "-e", "GITHUB_PERSONAL_ACCESS_TOKEN", "ghcr.io/github/github-mcp-server"},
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
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-filesystem", "{workspace}"},
		ReadOnlyTools: []string{"read_file", "read_text_file", "read_media_file", "read_multiple_files", "list_directory",
			"list_directory_with_sizes", "directory_tree", "search_files", "get_file_info", "list_allowed_directories"},
		Setup: "Needs Node.js (npx).",
	},
	"fetch": {
		Name: "fetch", Version: "1.0.0", Description: "Fetch web pages as markdown (mcp-server-fetch)",
		Command: "uvx", Args: []string{"mcp-server-fetch"},
		Permissions: []string{"network"}, ReadOnlyTools: []string{"fetch"},
		Setup: "Needs uv (uvx). Kite also has a built-in `fetch` tool.",
	},
	"browser": {
		Name: "browser", Version: "1.0.0", Description: "Browser automation with Playwright (@playwright/mcp)",
		Command: "npx", Args: []string{"-y", "@playwright/mcp@latest", "--headless"},
		Permissions:   []string{"network"},
		ReadOnlyTools: []string{"browser_snapshot", "browser_take_screenshot", "browser_console_messages", "browser_network_requests"},
		Setup:         "Needs Node.js (npx); downloads a browser on first use.",
	},
	"git": {
		Name: "git", Version: "1.0.0", Description: "Git repository operations (mcp-server-git)",
		Command: "uvx", Args: []string{"mcp-server-git", "--repository", "{workspace}"},
		ReadOnlyTools: []string{"git_status", "git_diff_unstaged", "git_diff_staged", "git_diff", "git_log", "git_show", "git_branch"},
		Setup:         "Needs uv (uvx).",
	},
	"sqlite": {
		Name: "sqlite", Version: "1.0.0", Description: "Query a SQLite database in the workspace (mcp-server-sqlite)",
		Command: "uvx", Args: []string{"mcp-server-sqlite", "--db-path", "{workspace}/data.db"},
		ReadOnlyTools: []string{"read_query", "list_tables", "describe_table"},
		Setup:         "Needs uv (uvx). Edit args in the manifest to point at your database file.",
	},
	"postgres": {
		Name: "postgres", Version: "1.0.0", Description: "Read-only PostgreSQL access",
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-postgres", "${POSTGRES_URL}"},
		Env:         map[string]string{"POSTGRES_URL": "secret:postgres_url"},
		Permissions: []string{"network", "secrets:postgres_url"}, ReadOnlyTools: []string{"query"},
		Setup: "Needs Node.js and a connection string: kite secrets set postgres_url.",
	},
	"slack": {
		Name: "slack", Version: "1.0.0", Description: "Slack channels and messages",
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-slack"},
		Env:           map[string]string{"SLACK_BOT_TOKEN": "secret:slack_bot_token", "SLACK_TEAM_ID": "secret:slack_team_id"},
		Permissions:   []string{"network", "secrets:slack_bot_token", "secrets:slack_team_id"},
		ReadOnlyTools: []string{"slack_list_channels", "slack_get_channel_history", "slack_get_thread_replies", "slack_get_users", "slack_get_user_profile"},
		Setup:         "Needs Node.js and secrets: kite secrets set slack_bot_token; kite secrets set slack_team_id",
	},
	"notion": {
		Name: "notion", Version: "1.0.0", Description: "Notion pages and databases (official Notion MCP server)",
		Command: "npx", Args: []string{"-y", "@notionhq/notion-mcp-server"},
		Env:         map[string]string{"NOTION_TOKEN": "secret:notion_token"},
		Permissions: []string{"network", "secrets:notion_token"},
		Setup:       "Needs Node.js and an integration token: kite secrets set notion_token",
	},
	"linear": {
		Name: "linear", Version: "1.0.0", Description: "Linear issues via Linear's remote MCP server (OAuth in browser)",
		Command: "npx", Args: []string{"-y", "mcp-remote", "https://mcp.linear.app/sse"},
		Permissions: []string{"network"},
		Setup:       "Needs Node.js; opens a browser for Linear OAuth on first run.",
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
