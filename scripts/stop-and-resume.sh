#!/usr/bin/env bash
set -euo pipefail

# Watch scraper logs for a hang (0.0 rps idle interval),
# then print the resume page.

IDLE_THRESHOLD=1
idle_count=0

# Seed resume page from existing logs so we have it immediately.
resume_page=$(docker logs --tail 5000 anigraph-backend 2>&1 | grep 'discovered users' | tail -1 | grep -oP 'page[^0-9]*\K[0-9]+' | head -1)
resume_page=${resume_page:-0}

echo "Current discovery page: $resume_page"
echo "Watching for hang (${IDLE_THRESHOLD} consecutive idle intervals)..."

while IFS= read -r line; do
  # Track discovery pages (escaped JSON: \\\"page\\\":1234)
  if [[ "$line" == *'discovered users'* ]]; then
    page=$(echo "$line" | grep -oP 'page.{0,5}:\s*\K[0-9]+' | head -1)
    if [[ -n "$page" ]]; then
      resume_page=$page
      idle_count=0
    fi
  fi

  # Track idle intervals from stats lines
  if [[ "$line" == *'interval_rps'* ]]; then
    rps=$(echo "$line" | grep -oP 'interval_rps[^0-9]*\K[0-9]+\.[0-9]+')
    if [[ -n "$rps" ]]; then
      if [[ "$rps" == "0.0" ]]; then
        (( idle_count++ )) || true
        echo "  idle interval #${idle_count}/${IDLE_THRESHOLD} (rps=$rps)"
      else
        idle_count=0
      fi

      if (( idle_count >= IDLE_THRESHOLD && resume_page > 0 )); then
        echo ""
        echo -e "\033[1;31m=== HANG DETECTED ===\033[0m"
        echo -e "\033[1;31mLast discovery page: $resume_page\033[0m"
        echo ""
        echo -e "\033[1;31mTo stop:   sudo docker-compose -f docker-compose-dev.yml down\033[0m"
        echo -e "\033[1;31mTo resume: --start-page $resume_page\033[0m"
        exit 0
      fi
    fi
  fi
done < <(docker logs -f --since "$(date -u +%Y-%m-%dT%H:%M:%SZ)" anigraph-backend 2>&1)
