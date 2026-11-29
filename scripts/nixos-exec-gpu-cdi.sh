#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 1 ]]; then
	printf 'Usage: %s CDI_DIRECTORY\n' "${0##*/}" >&2
	exit 2
fi

source_spec=/run/cdi/nvidia-container-toolkit.json
smi=$(jq -er '.containerEdits.mounts[] | select(.containerPath == "/usr/bin/nvidia-smi") | .hostPath' "$source_spec")
cuda=$(jq -er '.containerEdits.mounts[] | select(.containerPath | test("^/nix/store/[^/]+/lib/libcuda\\.so\\.")) | .hostPath' "$source_spec")
driver_libs=$(dirname "$cuda")
loader=$(LC_ALL=C readelf -lW "$smi" | sed -n 's/.*Requesting program interpreter: \(.*\)]/\1/p')
if [[ ! -x $loader || ! -e $driver_libs/libcuda.so.1 ]]; then
	printf 'NVIDIA driver libraries or the nvidia-smi ELF interpreter were not found\n' >&2
	exit 1
fi

mkdir -p -- "$1"
output=$(realpath -- "$1")
temporary=$(mktemp -d "$output/.q15-nvidia.XXXXXXXX")
trap 'rm -rf -- "$temporary"' EXIT

# Run the host utility through its matching loader without occupying a path in the exec Nix store.
cat >"$temporary/q15-nvidia-smi" <<EOF
#!/bin/sh
exec /run/q15-nvidia/glibc/${loader##*/} --library-path /run/q15-nvidia/glibc:/run/opengl-driver/lib /run/q15-nvidia/nvidia-smi "\$@"
EOF
chmod 755 "$temporary/q15-nvidia-smi"

jq --arg driver "$driver_libs" --arg glibc "${loader%/*}" \
	--arg smi "$smi" --arg wrapper "$output/q15-nvidia-smi" '
	def mount($source; $target):
		{hostPath: $source, containerPath: $target, options: ["ro", "nosuid", "nodev", "bind"]};
	.kind = "q15.co/nvidia-gpu"
	| .containerEdits.mounts = [
		mount($driver; "/run/opengl-driver/lib"),
		mount($glibc; "/run/q15-nvidia/glibc"),
		mount($smi; "/run/q15-nvidia/nvidia-smi"),
		mount($wrapper; "/usr/bin/nvidia-smi")
	]
	| .containerEdits.env |= (
		(. // []) | map(select(test("^(NVIDIA_CTK_LIBCUDA_DIR|LD_LIBRARY_PATH)=") | not))
		+ ["NVIDIA_CTK_LIBCUDA_DIR=/run/opengl-driver/lib", "LD_LIBRARY_PATH=/run/opengl-driver/lib"]
	)
	| .containerEdits.hooks |= ((. // []) | map(select(.args[1] != "update-ldcache")))
' "$source_spec" >"$temporary/q15-nvidia-gpu.json"

mv -f -- "$temporary/q15-nvidia-smi" "$output/"
mv -f -- "$temporary/q15-nvidia-gpu.json" "$output/"
