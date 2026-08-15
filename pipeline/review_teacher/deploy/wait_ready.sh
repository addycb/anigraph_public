#!/usr/bin/env bash
# Poll a freshly provisioned droplet until cloud-init finishes the
# review-teacher OS bootstrap and the host is stable enough to survive
# the next SSH-heavy stage. The marker file /var/log/review-teacher-
# bootstrap.done is written by the systemd unit declared in
# deploy/cloud-init.yaml.
#
# Usage:
#   bash wait_ready.sh root@1.2.3.4 [timeout_sec]
#
# Exit codes: 0 ready, 1 timeout, 2 usage error.

set -euo pipefail

REMOTE="${1:-}"
TIMEOUT="${2:-1800}"  # 30 min default; MI300X bootstrap + ROCm pip install isn't quick
INTERVAL="${INTERVAL:-15}"
STABLE_SUCCESSES="${STABLE_SUCCESSES:-3}"

if [[ -z "$REMOTE" ]]; then
  echo "usage: $0 user@host [timeout_sec]" >&2
  exit 2
fi

SSH_OPTS=(-o StrictHostKeyChecking=accept-new -o ConnectTimeout=5 -o BatchMode=yes)
REMOTE_CHECK='
  test -f /var/log/review-teacher-bootstrap.done || exit 10
  python3 -c "import ensurepip" >/dev/null 2>&1 || exit 11
  fuser /var/lib/dpkg/lock >/dev/null 2>&1 && exit 14
  fuser /var/lib/dpkg/lock-frontend >/dev/null 2>&1 && exit 15
'

echo "[wait] polling $REMOTE for bootstrap marker + apt/ssh stability (timeout ${TIMEOUT}s)"
start=$(date +%s)
stable=0
while :; do
  now=$(date +%s)
  if (( now - start > TIMEOUT )); then
    echo "[wait] timed out after ${TIMEOUT}s" >&2
    echo "[wait] last 20 lines of bootstrap log:" >&2
    ssh "${SSH_OPTS[@]}" "$REMOTE" 'tail -n 20 /var/log/review-teacher-bootstrap.log 2>/dev/null || echo "(no log yet)"' >&2 || true
    exit 1
  fi
  if ssh "${SSH_OPTS[@]}" "$REMOTE" "$REMOTE_CHECK" 2>/dev/null; then
    stable=$((stable + 1))
    if (( stable >= STABLE_SUCCESSES )); then
      echo "[wait] ready after $((now - start))s"
      exit 0
    fi
  else
    stable=0
  fi
  sleep "$INTERVAL"
done
