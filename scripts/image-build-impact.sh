#!/usr/bin/env bash
set -euo pipefail

agent=false
exec_service=false
proxy=false
web=false
ui=false

matches_any() {
	local file="$1"
	shift
	local pattern

	for pattern in "$@"; do
		# shellcheck disable=SC2254 # Intentional path glob matching.
		case "${file}" in
		${pattern}) return 0 ;;
		esac
	done
	return 1
}

while IFS= read -r file; do
	[[ -n ${file} ]] || continue

	if matches_any "${file}" \
		"systems/agent/**" \
		"libs/exec-contract/**" \
		"libs/proxy-contract/approval/**" \
		"libs/chat-contract/**" \
		"libs/decision/**" \
		".containerignore" \
		"go.work" \
		"go.work.sum" \
		"containers/agent.Containerfile"; then
		agent=true
	fi

	if matches_any "${file}" \
		"systems/exec/**" \
		"libs/exec-contract/**" \
		"libs/proxy-contract/**" \
		".containerignore" \
		"go.work" \
		"go.work.sum" \
		"containers/exec-floor.txt" \
		"containers/exec.Containerfile"; then
		exec_service=true
	fi

	if matches_any "${file}" \
		"systems/proxy/**" \
		"libs/proxy-contract/**" \
		"libs/decision/**" \
		".containerignore" \
		"go.work" \
		"go.work.sum" \
		"containers/proxy.Containerfile"; then
		proxy=true
	fi

	if matches_any "${file}" \
		"systems/web/**" \
		"brand/svg/**" \
		"libs/chat-contract/**" \
		".containerignore" \
		"go.work" \
		"go.work.sum" \
		"scripts/tool-versions.sh" \
		"containers/web.Containerfile"; then
		web=true
	fi

	if matches_any "${file}" \
		"systems/web/ui/**" \
		"systems/web/internal/server/**" \
		"brand/svg/**" \
		"scripts/sync-ui-brand.py" \
		"libs/chat-contract/browser/**" \
		"libs/proxy-contract/approval/**" \
		"scripts/tool-versions.sh" \
		"scripts/project-setup.sh" \
		"scripts/check-ui-*" \
		"scripts/generate-ui-protocol.py" \
		"scripts/lib/common.sh" \
		"scripts/fmt.sh" \
		"scripts/lint-changed.sh" \
		"scripts/image-build-impact*" \
		"Makefile" \
		"flake.nix" \
		".github/workflows/pull-request.yml" \
		".containerignore" \
		"containers/web.Containerfile"; then
		ui=true
	fi
done

printf '{"agent":%s,"exec":%s,"proxy":%s,"web":%s,"ui":%s}\n' "${agent}" "${exec_service}" "${proxy}" "${web}" "${ui}"
