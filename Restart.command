#!/bin/zsh
set -eu
cd "${0:A:h}"
umask 077
domain="gui/$(id -u)"
label=local.whatsapp-self-chat
job="$domain/$label"
if [[ ! -x ./bridge ]]; then
  echo "The bridge executable is missing."
  exit 1
fi
if launchctl print "$job" >/dev/null 2>&1; then
  if [[ -s .state/selected-thread ]]; then
    cat .state/selected-thread > .state/update-session
  fi
  launchctl kickstart -k "$job"
else
  launchctl bootstrap "$domain" "$HOME/Library/LaunchAgents/$label.plist"
fi
for attempt in {1..60}; do
  if curl -fsS --max-time 1 http://127.0.0.1:17439/health >/dev/null 2>&1; then
    echo "Bridge started. Send /help in a one-person WhatsApp group with CrabGPT on to check the new commands."
    exit 0
  fi
  sleep 0.25
done
echo "Could not verify startup. Check .state/errors.log."
exit 1
