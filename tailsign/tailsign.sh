#!/bin/bash
set -euo pipefail

if (( $# > 1 )); then
    echo "Usage: $0 [node-name-filter]" >&2
    exit 2
fi

node_filter=${1-}
status_json=$(tailscale lock status --json)

print_nodes() {
    jq -r --arg filter "$node_filter" '
      def matches_filter:
        ($filter == "") or ((.DNSName // "") | ascii_downcase | contains($filter | ascii_downcase));
      [
        (.VisiblePeers[]? | select(matches_filter) | [.DNSName, .NodeKey, "SIGNED"]),
        (.FilteredPeers[]? | select(matches_filter) | [.DNSName, .NodeKey, "UNSIGNED"])
      ]
      | sort_by(.[0])[]
      | @tsv
    ' <<< "$1"
}

filtered_nodes=$(print_nodes "$status_json")

if [[ -z "$filtered_nodes" ]]; then
    if [[ -n "$node_filter" ]]; then
        echo "No nodes match '$node_filter'."
    else
        echo "No nodes found."
    fi
    exit 0
fi

if [[ -n "$node_filter" ]]; then
    echo "Nodes matching '$node_filter':"
else
    echo "Tailnet nodes:"
fi
printf 'DNS name\tNode key\tStatus\n%s\n' "$filtered_nodes"

# Listing without a filter is read-only. A filter must be supplied to enable signing.
if [[ -z "$node_filter" ]]; then
    echo
    echo "To sign matching nodes, rerun with a node-name filter: $0 <filter>"
    exit 0
fi

unsigned_keys=$(jq -r --arg filter "$node_filter" '
  .FilteredPeers[]?
  | select((.DNSName // "") | ascii_downcase | contains($filter | ascii_downcase))
  | .NodeKey
' <<< "$status_json")

if [[ -z "$unsigned_keys" ]]; then
    echo "All matching nodes are signed."
    exit 0
fi

echo
read -r -p "Sign these nodes? [y/N] " answer
[[ "$answer" == "y" ]] || exit 0

while IFS= read -r key; do
    [[ -n "$key" ]] && tailscale lock sign "$key"
done <<< "$unsigned_keys"

echo
echo "Result:"
print_nodes "$(tailscale lock status --json)"
