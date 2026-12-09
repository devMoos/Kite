# Third-party notices

The web dashboard (`internal/server/web`) embeds the following assets. Nothing is loaded from a CDN at runtime.

| Asset | Version | License | Used in |
|---|---|---|---|
| [Lucide](https://lucide.dev) icons (`lucide-static`) | 1.89.0 | ISC | `internal/server/web/kit.js` (`ICONS`) |
| [LobeHub Icons](https://github.com/lobehub/lobe-icons) (`@lobehub/icons-static-svg`) | 1.107.0 | MIT | `kit.js` (`LOGOS`: DeepSeek, Qwen, Z.ai/GLM, Kimi, OpenRouter, Ollama, vLLM, MCP) |
| [Simple Icons](https://simpleicons.org) | 16.40.0 | CC0-1.0 | `kit.js` (`LOGOS`: GitHub, Git, PostgreSQL, SQLite, Linear, Notion, Algolia, Brevo, Calendly, Google Docs, Google Sheets, HubSpot, Mailchimp, Webflow, Mixpanel, Bitly) |
| [Inter](https://rsms.me/inter/) variable font (`@fontsource-variable/inter`, Latin subset) | 5.3.1 | SIL Open Font License 1.1 | `internal/server/web/fonts/inter.woff2` |
| [Geist](https://vercel.com/font) Sans and Mono variable fonts | — | SIL Open Font License 1.1 | `internal/server/web/fonts/geist.woff2`, `geist-mono.woff2` |
| [Figtree](https://github.com/erikdkennedy/figtree) variable font | — | SIL Open Font License 1.1 | `internal/server/web/fonts/figtree.woff2` |
| [svg-logos](https://github.com/gilbarbara/logos) by Gil Barbara | — | CC0-1.0 | `kit.js` (logos of catalog apps and of connectable services) |

**Trademarks.** Product names and logos are trademarks of their respective owners. Kite shows them only to identify the model providers and tools it is compatible with. Showing them does not imply endorsement or affiliation.

Go module dependencies and their licenses are listed in `go.mod`: `modernc.org/sqlite` (BSD-3-Clause), `gopkg.in/yaml.v3` (MIT and Apache-2.0), `golang.org/x/sys` and `golang.org/x/term` (BSD-3-Clause).
