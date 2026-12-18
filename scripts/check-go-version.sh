#!/bin/sh
# Проверяет, что версия Go в Dockerfile совпадает с toolchain из go.mod.
# Dependabot обновляет их независимо, поэтому расхождение ловим в CI.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)

toolchain=$(sed -n 's/^toolchain go\([0-9.]*\)$/\1/p' "$root/go.mod")
if [ -z "$toolchain" ]; then
	toolchain=$(sed -n 's/^go \([0-9.]*\)$/\1/p' "$root/go.mod")
fi
docker_go=$(sed -n 's/^FROM golang:\([0-9.]*\)[-@ ].*/\1/p' "$root/Dockerfile" | head -n 1)

if [ -z "$toolchain" ] || [ -z "$docker_go" ]; then
	echo "check-go-version: cannot detect versions (go.mod: '$toolchain', Dockerfile: '$docker_go')" >&2
	exit 1
fi

if [ "$toolchain" != "$docker_go" ]; then
	echo "check-go-version: Dockerfile uses golang:$docker_go but go.mod toolchain is go$toolchain" >&2
	exit 1
fi

echo "check-go-version: OK (go$toolchain)"
