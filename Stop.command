#!/bin/zsh
set -eu
launchctl bootout "gui/$(id -u)/local.whatsapp-self-chat"
echo "Stopped the bridge. To revoke WhatsApp access, unlink it on your phone."
