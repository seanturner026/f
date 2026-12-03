#!/bin/bash
# @ file suggestions for Claude Code (fileSuggestion in ~/.claude/settings.json):
# in an f feature, only its worktrees; in a git repo, its files; elsewhere,
# files under the directory. Files the branch changed first, fuzzy-matched on
# what you typed. Prints at most 15 paths.
query=$(jq -r '.query // ""')
root=${CLAUDE_PROJECT_DIR:-$PWD}
cd "$root" || exit 0

list() { # $1: repo dir ("." for root), $2: path prefix
  local base
  base=$(git -C "$1" rev-parse --abbrev-ref origin/HEAD 2>/dev/null)
  { [ -n "$base" ] && git -C "$1" diff --name-only "$base"...HEAD 2>/dev/null
    git -C "$1" ls-files -mo --exclude-standard 2>/dev/null
    git -C "$1" ls-files 2>/dev/null; } | sed "s|^|$2|"
}

# The list is cached for a few seconds: one @ query runs this per keystroke.
cache=${TMPDIR:-/tmp}/f-file-suggestion-$(printf %s "$root" | cksum | cut -d' ' -f1)
if [ -z "$(find "$cache" -mtime -15s 2>/dev/null)" ]; then
  {
    if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
      list . ""
    else
      for d in */; do [ -e "$d.git" ] && list "${d%/}" "$d"; done
    fi
  } | awk '!seen[$0]++' >"$cache.$$"
  if [ ! -s "$cache.$$" ]; then # not git: plain files, hidden ones skipped, capped
    find . -maxdepth 6 -type f -not -path '*/.*' 2>/dev/null | sed 's|^\./||' | head -50000 >"$cache.$$"
  fi
  mv "$cache.$$" "$cache"
fi

if [ -z "$query" ]; then
  head -15 "$cache" # changed files first
else
  fzf --filter "$query" --scheme=path --tiebreak=end,length,index <"$cache" 2>/dev/null | head -15
fi
