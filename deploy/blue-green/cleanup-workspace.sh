#!/usr/bin/env bash
set -Eeuo pipefail

usage() {
  cat <<'EOF'
Usage: cleanup-workspace.sh [--root DIR] [--min-age-hours N] [--dry-run|--execute]

Removes only stale, tool-owned temporary build/staging directories. It never
removes artifacts/, user release directories, Docker volumes, or shared caches.
EOF
}

root=''
mode=--dry-run
min_age_hours=24
while [[ $# -gt 0 ]]; do
  case "$1" in
    --root) [[ $# -ge 2 ]] || usage; root="$2"; shift 2 ;;
    --min-age-hours) [[ $# -ge 2 ]] || usage; min_age_hours="$2"; shift 2 ;;
    --dry-run|--execute) mode="$1"; shift ;;
    *) usage >&2; exit 2 ;;
  esac
done
[[ "$min_age_hours" =~ ^[0-9]+$ ]] || { printf 'invalid_min_age_hours=%s\n' "$min_age_hours" >&2; exit 2; }

if [[ -z "$root" ]]; then
  root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
else
  root="$(cd "$root" && pwd -P)"
fi

now="$(date +%s)"
cutoff=$((now - min_age_hours * 3600))
candidates=()
add_candidate() {
  local path="$1" real
  [[ -d "$path" && ! -L "$path" ]] || return 0
  real="$(cd "$path" && pwd -P)"
  [[ "$real" == "$root"/* ]] || { printf 'cleanup_workspace_blocked=path_outside_root path=%s\n' "$path" >&2; exit 1; }
  [[ "$(stat -c %Y "$real" 2>/dev/null || stat -f %m "$real")" -lt "$cutoff" ]] || return 0
  candidates+=("$real")
}

for path in "$root"/.deploy-staging-*; do add_candidate "$path"; done
for parent in "$root"/.local-tests/build-temp "$root"/.local-tests/build-input "$root"/build-temp "$root"/build-input; do
  [[ -d "$parent" && ! -L "$parent" ]] || continue
  while IFS= read -r -d '' path; do add_candidate "$path"; done < <(find "$parent" -mindepth 1 -maxdepth 1 -type d -print0)
done

printf 'cleanup_workspace_plan root=%s candidates=%s min_age_hours=%s mode=%s\n' "$root" "${#candidates[@]}" "$min_age_hours" "$mode"
for path in "${candidates[@]}"; do printf 'cleanup_workspace_candidate=%s\n' "$path"; done
[[ "$mode" == --execute ]] || exit 0
for path in "${candidates[@]}"; do
  rm -rf -- "$path"
  [[ ! -e "$path" ]] || { printf 'cleanup_workspace_failed=not_removed path=%s\n' "$path" >&2; exit 1; }
done
printf 'cleanup_workspace=passed removed=%s\n' "${#candidates[@]}"
