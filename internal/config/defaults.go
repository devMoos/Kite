package config

// Default returns the built-in configuration.
//
// Prices are starting points taken from public price lists at the time of writing.
// Providers change them often, so `kite models` shows them and users edit config.yaml.
func Default() *Config {
	return &Config{
		DefaultMode: "auto",
		Providers: map[string]Provider{
			"deepseek": {
				BaseURL: "https://api.deepseek.com/v1",
				KeyEnv:  []string{"KITE_DEEPSEEK_API_KEY", "DEEPSEEK_API_KEY"},
			},
			"qwen": {
				BaseURL: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
				KeyEnv:  []string{"KITE_QWEN_API_KEY", "DASHSCOPE_API_KEY"},
			},
			"glm": {
				BaseURL: "https://api.z.ai/api/paas/v4",
				KeyEnv:  []string{"KITE_GLM_API_KEY", "ZAI_API_KEY", "ZHIPUAI_API_KEY"},
			},
			"kimi": {
				BaseURL: "https://api.moonshot.ai/v1",
				KeyEnv:  []string{"KITE_KIMI_API_KEY", "MOONSHOT_API_KEY"},
			},
			"openrouter": {
				BaseURL: "https://openrouter.ai/api/v1",
				KeyEnv:  []string{"KITE_OPENROUTER_API_KEY", "OPENROUTER_API_KEY"},
			},
			"ollama": {
				BaseURL: "http://127.0.0.1:11434/v1",
				Local:   true,
			},
			"vllm": {
				BaseURL: "http://127.0.0.1:8000/v1",
				Local:   true,
			},
		},
		Models: map[string]Model{
			"deepseek-flash": {
				Provider: "deepseek", ID: "deepseek-v4-flash", ContextWindow: 128000, MaxOutput: 8192,
				Price: Price{Input: 0.14, CachedInput: 0.0028, Output: 0.28},
				Tags:  []string{"coding", "chat", "cheap"},
			},
			"deepseek-pro": {
				Provider: "deepseek", ID: "deepseek-v4-pro", ContextWindow: 128000, MaxOutput: 16384,
				Price: Price{Input: 1.74, CachedInput: 0.145, Output: 3.48},
				Tags:  []string{"coding", "reasoning", "strong"},
			},
			"qwen-flash": {
				Provider: "qwen", ID: "qwen-flash", ContextWindow: 128000, MaxOutput: 8192,
				Price: Price{Input: 0.05, CachedInput: 0.01, Output: 0.40},
				Tags:  []string{"chat", "cheap"},
			},
			"qwen-coder": {
				Provider: "qwen", ID: "qwen3-coder-plus", ContextWindow: 256000, MaxOutput: 16384,
				Price: Price{Input: 1.00, CachedInput: 0.10, Output: 5.00},
				Tags:  []string{"coding", "long-context"},
			},
			"glm": {
				Provider: "glm", ID: "glm-4.6", ContextWindow: 200000, MaxOutput: 16384,
				Price: Price{Input: 0.60, CachedInput: 0.11, Output: 2.20},
				Tags:  []string{"coding", "agent"},
			},
			"kimi": {
				Provider: "kimi", ID: "kimi-k2.6", ContextWindow: 256000, MaxOutput: 16384,
				Price: Price{Input: 0.60, CachedInput: 0.15, Output: 2.50},
				Tags:  []string{"long-context", "agent", "strong"},
			},
			"openrouter-flash": {
				Provider: "openrouter", ID: "deepseek/deepseek-v4-flash", ContextWindow: 128000, MaxOutput: 8192,
				Price: Price{Input: 0.20, CachedInput: 0.02, Output: 0.40},
				Tags:  []string{"fallback"},
			},
			"local-qwen-coder": {
				Provider: "ollama", ID: "qwen3-coder:30b", ContextWindow: 32768, MaxOutput: 8192,
				Tags: []string{"local", "coding"},
			},
			"local-glm": {
				Provider: "ollama", ID: "glm4:9b", ContextWindow: 32768, MaxOutput: 4096,
				Tags: []string{"local"},
			},
			"vllm-default": {
				Provider: "vllm", ID: "default", ContextWindow: 32768, MaxOutput: 4096,
				Tags: []string{"local"},
			},
		},
		Tiers: map[string][]string{
			"fast":     {"deepseek-flash", "qwen-flash", "glm", "openrouter-flash"},
			"standard": {"deepseek-flash", "qwen-coder", "glm", "openrouter-flash"},
			"strong":   {"deepseek-pro", "kimi", "glm", "qwen-coder"},
			"long":     {"deepseek-flash", "kimi", "qwen-coder"},
			"local":    {"local-qwen-coder", "local-glm", "vllm-default"},
		},
		Budget: Budget{PerTaskUSD: 1.00, DailyUSD: 10.00, DowngradeAt: 0.8},
		Policy: Policy{
			Permission: "workspace-write",
			AllowCommands: []string{
				// inspection
				"ls", "dir", "pwd", "cat", "head", "tail", "wc", "grep", "rg", "find", "tree", "echo", "which", "where",
				"git status", "git diff", "git log", "git show", "git branch", "git add", "git commit", "git checkout -b",
				"git switch -c", "git stash", "git restore", "git rev-parse", "git ls-files",
				// build / test / lint
				"go build", "go test", "go vet", "go fmt", "gofmt", "go mod tidy", "golangci-lint",
				"npm test", "pnpm test", "yarn test", "npx tsc", "npx eslint", "npx prettier", "npx vitest", "npx jest", "tsc", "eslint", "prettier",
				"pytest", "python -m pytest", "python3 -m pytest", "ruff", "mypy", "black", "python -m unittest", "python3 -m unittest",
				"cargo build", "cargo test", "cargo check", "cargo clippy", "cargo fmt",
				"dotnet build", "dotnet test",
				"mvn test", "mvn -q test", "mvn compile", "mvn -q -DskipTests compile", "gradle test", "gradle classes", "./gradlew test", "./gradlew classes",
				"sbt test", "sbt compile", "cmake -S", "cmake --build", "ctest", "shellcheck",
			},
			AskCommands: []string{
				"rm", "del", "rmdir", "mv", "move", "cp", "copy", "chmod", "chown", "git reset", "git clean",
				"git rebase", "git merge", "git checkout", "git switch", "kill", "taskkill", "docker", "kubectl",
				"python", "python3", "node", "bash", "sh", "powershell", "pwsh", "cmd", "go run",
			},
			DenyCommands: []string{
				"sudo", "su", "doas", "rm -rf /", "rm -rf ~", "rm -rf /*", "mkfs", "dd if=", "shutdown", "reboot",
				"halt", "poweroff", "format", ":(){", "chmod -R 777 /", "git push --force", "git push -f",
				"diskpart", "reg delete", "bcdedit", "cipher /w",
			},
			NetworkCommands: []string{
				"curl", "wget", "ssh", "scp", "sftp", "rsync", "nc", "ncat", "telnet", "ftp",
				"git push", "git pull", "git fetch", "git clone", "npm install", "npm i", "npm ci", "pnpm install",
				"pnpm add", "yarn add", "yarn install", "pip install", "pip3 install", "uv pip", "uv add", "poetry add",
				"go get", "go install", "cargo add", "cargo install", "Invoke-WebRequest", "iwr", "Invoke-RestMethod", "irm",
			},
			Network: false,
			ProtectedPaths: []string{
				".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "id_rsa*", "id_ed25519*", ".ssh/*",
				".aws/*", ".npmrc", ".pypirc", ".netrc", ".git-credentials", "*.kdbx", "secrets.*",
			},
			CommandTimeoutSec: 300,
			MaxOutputBytes:    30000,
		},
		Sandbox: Sandbox{Isolation: "auto"},
		Agent: Agent{
			MaxSteps: 40, MaxRepairs: 2, AutoVerify: true, CompactAtFrac: 0.7, Temperature: 0.2, EscalateAfter: 2,
		},
		Server: Server{Addr: "127.0.0.1:7878", RatePerMinute: 120, MaxPermission: "workspace-write"},
	}
}
