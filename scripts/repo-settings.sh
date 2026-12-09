#!/usr/bin/env bash
# Applies the GitHub settings of the repository: description, topics, merge
# options, the default branch, rulesets for main and release tags, and the
# security features. Run it once as an admin of the repository, with the
# GitHub CLI logged in (gh auth login). Running it again is safe.
#
#   ./scripts/repo-settings.sh [owner/repo]
set -euo pipefail
repo="${1:-devmoos/kite}"

echo "repository settings"
gh api -X PATCH "repos/$repo" --silent \
  -f description="Lightweight, secure, cost-aware agent runtime for coding and automation. Single Go binary for Linux, Windows and macOS." \
  -f homepage="https://github.com/$repo/releases/latest" \
  -F has_issues=true -F has_wiki=false -F has_projects=false -F has_discussions=true \
  -F allow_squash_merge=true -F allow_merge_commit=false -F allow_rebase_merge=false \
  -F allow_auto_merge=true -F delete_branch_on_merge=true -F allow_update_branch=true \
  -f squash_merge_commit_title=PR_TITLE -f squash_merge_commit_message=PR_BODY

echo "topics"
gh api -X PUT "repos/$repo/topics" --silent \
  -f 'names[]=ai-agents' -f 'names[]=agent-runtime' -f 'names[]=llm' -f 'names[]=coding-agent' \
  -f 'names[]=automation' -f 'names[]=golang' -f 'names[]=cli' -f 'names[]=security' \
  -f 'names[]=sandbox' -f 'names[]=deepseek' -f 'names[]=mcp' -f 'names[]=webhooks'

echo "default branch: main"
if ! gh api "repos/$repo/branches/main" --silent 2>/dev/null; then
  sha="$(gh api "repos/$repo/commits/HEAD" --jq .sha)"
  gh api -X POST "repos/$repo/git/refs" --silent -f ref=refs/heads/main -f sha="$sha"
fi
gh api -X PATCH "repos/$repo" --silent -f default_branch=main

echo "security: private vulnerability reporting, Dependabot alerts and fixes, CodeQL"
gh api -X PUT "repos/$repo/private-vulnerability-reporting" --silent
gh api -X PUT "repos/$repo/vulnerability-alerts" --silent
gh api -X PUT "repos/$repo/automated-security-fixes" --silent
gh api -X PATCH "repos/$repo/code-scanning/default-setup" --silent -f state=configured \
  || echo "  CodeQL default setup could not be turned on (needs a public repository or GitHub Advanced Security)"

# put_ruleset NAME JSON: create the ruleset or replace the one with that name
put_ruleset() {
  local id
  id="$(gh api "repos/$repo/rulesets" --jq ".[] | select(.name == \"$1\") | .id")"
  if [ -n "$id" ]; then
    gh api -X PUT "repos/$repo/rulesets/$id" --silent --input - <<<"$2"
  else
    gh api -X POST "repos/$repo/rulesets" --silent --input - <<<"$2"
  fi
}

# main: changes only through a pull request with green CI, one approval and
# resolved conversations; no force-push, no deletion. Admins may merge their
# own pull request without an approval (bypass through a pull request only,
# never by pushing directly).
echo "ruleset: main"
put_ruleset "main" '{
  "name": "main",
  "target": "branch",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["~DEFAULT_BRANCH"], "exclude": []}},
  "bypass_actors": [{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "pull_request"}],
  "rules": [
    {"type": "deletion"},
    {"type": "non_fast_forward"},
    {"type": "pull_request", "parameters": {
      "required_approving_review_count": 1,
      "dismiss_stale_reviews_on_push": true,
      "require_code_owner_review": true,
      "require_last_push_approval": false,
      "required_review_thread_resolution": true,
      "allowed_merge_methods": ["squash"]
    }},
    {"type": "required_status_checks", "parameters": {
      "strict_required_status_checks_policy": false,
      "required_status_checks": [
        {"context": "test (ubuntu-latest)"},
        {"context": "test (windows-latest)"},
        {"context": "test (macos-latest)"},
        {"context": "cross"},
        {"context": "sdk"},
        {"context": "image"}
      ]
    }}
  ]
}'

# release tags: once pushed, a v* tag is not moved or deleted
echo "ruleset: release tags"
put_ruleset "release tags" '{
  "name": "release tags",
  "target": "tag",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["refs/tags/v*"], "exclude": []}},
  "bypass_actors": [{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}],
  "rules": [{"type": "deletion"}, {"type": "non_fast_forward"}, {"type": "update"}]
}'

echo "done: https://github.com/$repo/settings"
