#!/usr/bin/env bash
# rename-agent-to-connector.sh renames the in-cluster component from "agent" to
# "connector" in paths and text, so "agent" is left meaning an AI agent only.
#
# Run from a clean tree, then `make proto`:
#   ./scripts/rename-agent-to-connector.sh && make proto
# It refuses a tree with uncommitted changes, so the rename's diff is its own;
# --force runs it anyway.
#
# Idempotent: a second run changes nothing. Each file keeps its line endings.
# Never touched: "AI agent(s)", "user agent"/User-Agent, links to agents.md and
# kb-agent-instructions.md, the AI-agent e2e test (agentUser), the AI-agent
# parts of ROADMAP.md, any line that contains "pre-rename" (the migration that
# renames the old table), CHANGELOG.md from its first "### Upgrading" or
# released "## [x.y.z]" heading down, and this script. Kept in the repository until it has also run on master, then
# deleted.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

if [ "${1:-}" != --force ] && ! { git diff --quiet && git diff --cached --quiet; }; then
  echo "uncommitted changes: commit or stash them first, so the rename's diff is its own (or pass --force)" >&2
  exit 1
fi

self=scripts/rename-agent-to-connector.sh
# Paths named "agent" that mean an AI agent.
keep_paths='^(docs/agents\.md|docs/assets/kb-agent-instructions\.md|tests/e2e/agent_user_test\.go|scripts/rename-agent-to-connector\.sh)$'

move_paths() {
  local old new n=0
  while IFS= read -r old; do
    new=$(printf '%s' "$old" | perl -pe 's/(?<![A-Za-z])agent/connector/g')
    [ "$new" = "$old" ] && continue
    mkdir -p "$(dirname "$new")"
    git mv "$old" "$new"
    n=$((n + 1))
  done < <(git ls-files | grep -i agent | grep -Ev "$keep_paths" || true)
  echo "moved $n paths"
}

# rewrite_file applies the ordered replacements to one file in place.
rewrite_file() {
  FILE="$1" perl -0777 -i -pe '
    my $file = $ENV{FILE};
    my $tail = "";
    if ($file eq "CHANGELOG.md" && /^(### Upgrading|## \[\d)/m) {
      $tail = substr($_, $-[0]); $_ = substr($_, 0, $-[0]);
    }
    # Protect what keeps its name behind placeholders, restored at the end.
    my @kept;
    my $hold = sub { push @kept, $_[0]; "\x00" . $#kept . "\x00" };
    s/^[^\n]*pre-rename[^\n]*$/$hold->($&)/gme;
    s/\bAI(?:\s+|-)agents?\b/$hold->($&)/gie;
    s/\buser[ -]agents?\b|\bUserAgent\b/$hold->($&)/gie;
    s/\bagents\.md\b|kb-agent-instructions|rename-agent-to-connector/$hold->($&)/ge;
    # ROADMAP.md on master says "agent" for an AI agent in Track 4 and a few lines.
    if ($file eq "ROADMAP.md") {
      s/^## Track 4:.*?(?=^## )/$hold->($&)/gmse;
      s/scoped agent identities|autonomous agents|taken by an agent|agents operating|privileged agent actions/$hold->($&)/ge;
    }
    s/[A-Za-z]*AgentUser\b|\bagentUser\b|\bagentSleeperPod\b|agent-bot|Agent bot/$hold->($&)/ge;

    # Most specific first. pkill -x matches the 15-character process name, which
    # cuts kbridge-connector short, so match its command line instead.
    s/"pkill", "-9", "-x", "kbridge-agent"/"pkill", "-9", "-f", "kbridge-connector --config"/g;
    s/kbridge-agent/kbridge-connector/g;
    s/(?<![A-Za-z])agent-tokens/connector-tokens/g;
    s/(?<![A-Za-z])agent_tokens/connector_tokens/g;
    s/AgentService/ConnectorService/g;
    s/(?<![A-Za-z])agentpb/connectorpb/g;
    s/KBRIDGE_AGENT_/KBRIDGE_CONNECTOR_/g;
    # New connector tokens are minted as kbc_. Unit tests keep kbat_ as the
    # old prefix that must still work, and a line naming both stays as is.
    if ($file =~ /_test\.go$/) {
      s/^([^\n]*)"agent token"(?=[^\n]*kbat_)/$1"kbat_ connector token"/gm;
    }
    if ($file !~ m{^internal/.*_test\.go$}) {
      s/^([^\n]*kbat_[^\n]*)$/my $l = $1; $l =~ s{kbat_}{kbc_}g unless $l =~ m{kbc_}; $l/gme;
    }
    # "the cluster agent" was said to tell it from an AI agent; now it is the connector.
    s/connects a(\s+)cluster agent\b/connects a$1cluster/g;
    s/\b(the|its|a|The|Its|A) cluster agent/$1 connector/g;
    # Articles: "an agent" becomes "a connector", also across a line break.
    s/\b([Aa])n(\s+)agent/$1$2connector/g;
    s/\b([Aa])n(\s+)Agent/$1$2Connector/g;
    s/AnAgent/AConnector/g;
    s/(?<![A-Za-z])agent/connector/g;
    s/Agent/Connector/g;
    s/(?<![A-Za-z])AGENT/CONNECTOR/g;

    1 while s/\x00(\d+)\x00/$kept[$1]/g;  # held text can hold placeholders
    $_ .= $tail;
  ' "$1"
}

gofmt_bin="$(go env GOROOT)/bin/gofmt"

# gofmt_clean says whether a Go file is gofmt-clean, ignoring CRLF.
gofmt_clean() {
  [ -z "$(perl -pe 's/\r\n/\n/' "$1" | "$gofmt_bin" -l)" ]
}

# gofmt_keep_eol realigns renamed Go code without changing a CRLF file to LF.
gofmt_keep_eol() {
  local f="$1" tmp
  tmp=$(mktemp)
  if grep -q $'\r' "$f"; then
    perl -pe 's/\r\n/\n/' "$f" | "$gofmt_bin" | perl -pe 's/\n/\r\n/' >"$tmp"
  else
    "$gofmt_bin" <"$f" >"$tmp"
  fi
  cmp -s "$f" "$tmp" || cat "$tmp" >"$f"
  rm -f "$tmp"
}

rewrite_text() {
  local f n=0 before fmt
  while IFS= read -r f; do
    [ "$f" = "$self" ] || [ "$f" = docs/assets/kb-agent-instructions.md ] && continue
    before=$(git hash-object "$f")
    # Realign only files that were gofmt-clean, so the rename adds no other churn.
    fmt=false
    case "$f" in *.go) gofmt_clean "$f" && fmt=true ;; esac
    rewrite_file "$f"
    $fmt && gofmt_keep_eol "$f"
    [ "$(git hash-object "$f")" != "$before" ] && n=$((n + 1))
  done < <(git grep -Il -i -e agent -e kbat_ || true)
  echo "rewrote $n files"
}

move_paths
rewrite_text
