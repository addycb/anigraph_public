#!/usr/bin/env bash
# Re-attach to a running (or recently finished) training run on a droplet.
#
# Usage:
#   bash tail.sh root@1.2.3.4          # tail the log file (Ctrl-C to leave; run continues)
#   bash tail.sh root@1.2.3.4 --tmux   # attach to the interactive tmux session
#   bash tail.sh root@1.2.3.4 --status # print status only
#   bash tail.sh root@1.2.3.4 --train  # tail the structured train_log.jsonl
#
# Status values (in artifacts/remote.status): running | ok | failed

set -euo pipefail

REMOTE="${1:-}"
MODE="${2:---log}"
REMOTE_DIR="${REMOTE_DIR:-anigraph}"
SESSION="${TMUX_SESSION:-review-teacher}"

if [[ -z "$REMOTE" ]]; then
  echo "usage: $0 user@host [--log|--tmux|--status|--train]" >&2
  exit 2
fi

ART="$REMOTE_DIR/pipeline/review_teacher/artifacts"

case "$MODE" in
  --status)
    ssh "$REMOTE" "cat $ART/remote.status 2>/dev/null || echo '(no status file — run not started from run_all.sh)'"
    ;;
  --tmux)
    # -t forces a tty so tmux can render
    ssh -t "$REMOTE" "tmux attach -t $SESSION"
    ;;
  --train)
    ssh "$REMOTE" "tail -n +1 -F $ART/train_log.jsonl"
    ;;
  --log|*)
    ssh "$REMOTE" "tail -n +1 -F $ART/remote.out"
    ;;
esac
