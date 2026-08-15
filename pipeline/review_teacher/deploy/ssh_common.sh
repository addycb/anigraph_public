#!/usr/bin/env bash
# Shared SSH/rsync helpers for deploy scripts.

set -euo pipefail

: "${REMOTE:?set REMOTE=user@host}"

SSH_OPTS_COMMON=(
  -o StrictHostKeyChecking=accept-new
  -o ConnectTimeout=5
  -o ServerAliveInterval=15
  -o ServerAliveCountMax=3
)

if [[ -n "${SSH_CONTROL_PATH:-}" ]]; then
  SSH_OPTS_COMMON+=(
    -o ControlMaster=auto
    -o ControlPersist=15m
    -o ControlPath="$SSH_CONTROL_PATH"
  )
fi

ssh_do() {
  ssh "${SSH_OPTS_COMMON[@]}" "$REMOTE" "$@"
}

rsync_ssh_cmd() {
  local parts=("ssh")
  local opt
  for opt in "${SSH_OPTS_COMMON[@]}"; do
    parts+=("$opt")
  done
  printf '%q ' "${parts[@]}"
}

open_ssh_master() {
  [[ -n "${SSH_CONTROL_PATH:-}" ]] || return 0
  mkdir -p "$(dirname "$SSH_CONTROL_PATH")"
  if ssh "${SSH_OPTS_COMMON[@]}" -O check "$REMOTE" >/dev/null 2>&1; then
    return 0
  fi
  ssh "${SSH_OPTS_COMMON[@]}" -MNf "$REMOTE"
}

close_ssh_master() {
  [[ -n "${SSH_CONTROL_PATH:-}" ]] || return 0
  ssh "${SSH_OPTS_COMMON[@]}" -O exit "$REMOTE" >/dev/null 2>&1 || true
}
