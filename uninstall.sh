#!/data/data/com.termux/files/usr/bin/bash
# Removes Phone MCP:
#   curl -fsSL https://raw.githubusercontent.com/Alexius2408/phone-mcp/main/uninstall.sh | bash
set -euo pipefail

NAME=phone-mcp
TITLE="Phone MCP"
BINS=(phone-mcp)
CONNECTOR_ID=phone

extra_cleanup() {
	# the hotspot helper phone-mcp put into /data/local/tmp (needs Shizuku)
	if [ -x "$BIN/rish" ]; then
		timeout 20 "$BIN/rish" -c "rm -f /data/local/tmp/phone-mcp-hotspot.dex" >/dev/null 2>&1 || true
	fi
	rm -rf /storage/emulated/0/Download/.phone-mcp 2>/dev/null || true
}

_t=$(mktemp -d "${TMPDIR:-/data/data/com.termux/files/usr/tmp}/amcp-un.XXXXXX")
for _f in scripts/lib.sh scripts/uninstall.sh; do
	if [ -n "${AMCP_LOCAL_SRC:-}" ]; then
		cp "$AMCP_LOCAL_SRC/mcp-settings/$_f" "$_t/${_f#scripts/}"
	elif [ -n "${AMCP_GH_TOKEN:-}" ]; then
		curl -fsSL -H "Authorization: Bearer $AMCP_GH_TOKEN" -H 'Accept: application/vnd.github.raw' \
			"https://api.github.com/repos/${AMCP_OWNER:-Alexius2408}/mcp-settings/contents/$_f?ref=main" -o "$_t/${_f#scripts/}"
	else
		curl -fsSL "https://raw.githubusercontent.com/${AMCP_OWNER:-Alexius2408}/mcp-settings/main/$_f" -o "$_t/${_f#scripts/}"
	fi
done
. "$_t/lib.sh"
. "$_t/uninstall.sh"
rm -rf "$_t"

connector_uninstall "$@"
