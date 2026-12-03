#!/data/data/com.termux/files/usr/bin/bash
# Installs Phone MCP:
#   curl -fsSL https://raw.githubusercontent.com/Alexius2408/phone-mcp/main/install.sh | bash
set -euo pipefail

NAME=phone-mcp
TITLE="Phone MCP"
REPO_NAME=phone-mcp
BINS=(phone-mcp)
PORT_MCP=8084 PORT_GATE=8085 PORT_TLS=18445
HOST=phone-mcp
TOKEN_KEY=PHONE_MCP_TOKEN

server_cmd() { printf '%s serve' "$BIN/phone-mcp"; }

write_env_keys() { # keeps your settings when you install again
	local f=$1
	if [ -f "$f" ]; then
		sed -i "s/^PHONE_MCP_ADDR=.*/PHONE_MCP_ADDR=\"127.0.0.1:$MCP_PORT\"/" "$f"
		return
	fi
	local kv=("PHONE_MCP_TOKEN=$TOKEN" "PHONE_MCP_ADDR=127.0.0.1:$MCP_PORT" "PHONE_MCP_LOG_LEVEL=info"
		PHONE_MCP_SHOW_SPECS=true PHONE_MCP_SHOW_LIVE=true PHONE_MCP_SHOW_NETWORK=true PHONE_MCP_SHOW_APPS=true
		PHONE_MCP_HIDE_ADDRESSES=true PHONE_MCP_HIDE_CARRIER=true PHONE_MCP_HIDE_IDS=true
		PHONE_MCP_APPROVAL_SECONDS=90 PHONE_MCP_CLOCK_PACKAGE= PHONE_MCP_TIMER_FALLBACK=true)
	local c
	for c in brightness volume flashlight vibrate dnd wifi bluetooth screen_timeout auto_rotate battery_saver location nfc; do
		kv+=("PHONE_MCP_CONTROL_${c^^}=ask")
	done
	for c in timer alarm open_app settings_page; do kv+=("PHONE_MCP_CONTROL_${c^^}=free"); done
	kv+=("PHONE_MCP_CONTROL_HOTSPOT=off") # experimental
	write_env "$f" "${kv[@]}"
}

after_install() {
	shizuku_setup "Wi-Fi, Bluetooth, Do Not Disturb, timers, alarms, opening apps and per-app storage."
}

_c=$(mktemp "${TMPDIR:-/data/data/com.termux/files/usr/tmp}/amcp-c.XXXXXX")
if [ -n "${AMCP_LOCAL_SRC:-}" ]; then
	cp "$AMCP_LOCAL_SRC/mcp-settings/scripts/connector.sh" "$_c"
elif [ -n "${AMCP_GH_TOKEN:-}" ]; then
	curl -fsSL -H "Authorization: Bearer $AMCP_GH_TOKEN" -H 'Accept: application/vnd.github.raw' \
		"https://api.github.com/repos/${AMCP_OWNER:-Alexius2408}/mcp-settings/contents/scripts/connector.sh?ref=main" -o "$_c"
else
	curl -fsSL "https://raw.githubusercontent.com/${AMCP_OWNER:-Alexius2408}/mcp-settings/main/scripts/connector.sh" -o "$_c"
fi
. "$_c"
rm -f "$_c"
connector_main "$@"
