#!/bin/zsh
set -eu
cd "${0:A:h}"
umask 077
label=local.whatsapp-self-chat
domain="gui/$(id -u)"
mkdir -p .state
if ! launchctl print "$domain/$label" >/dev/null 2>&1; then
  cat > .state/service.plist <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>$label</string>
<key>WorkingDirectory</key><string>$PWD</string>
<key>ProgramArguments</key><array><string>$PWD/bridge</string></array>
<key>EnvironmentVariables</key><dict>
<key>PATH</key><string>$HOME/.local/bin:$HOME/.deno/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>
<key>HOME</key><string>$HOME</string></dict>
<key>StandardErrorPath</key><string>$PWD/.state/errors.log</string>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
</dict></plist>
PLIST
  launchctl bootstrap "$domain" "$PWD/.state/service.plist"
fi
for attempt in {1..60}; do
  if [[ -s .state/setup-url ]] && curl -fsS --max-time 1 http://127.0.0.1:17439/health >/dev/null 2>&1; then
    open -a Safari "$(<.state/setup-url)"
    exit 0
  fi
  sleep 0.25
done
echo "Could not start the bridge. Check .state/errors.log."
exit 1
