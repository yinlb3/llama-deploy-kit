#!/bin/sh
# @author yinlb, kimi-flash, deepseek-flash
# Thin wrapper around the Go regression smoke engine in llm-tool.
# Exit codes: 0 completed (no regression candidate), 3 regression candidate(s), 1 error.

set -u

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
OS_NAME=$(uname -s | tr 'A-Z' 'a-z')
case "$OS_NAME" in
    darwin*) OS_NAME=darwin ;;
    mingw*|msys*|cygwin*) OS_NAME=windows ;;
esac
case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64 ;;
    arm64|aarch64) ARCH=arm64 ;;
    *) ARCH=amd64 ;;
esac

EXE="$SCRIPT_DIR/bin/llm-tool-${OS_NAME}-${ARCH}"
if [ ! -f "$EXE" ]; then EXE="$SCRIPT_DIR/bin/llm-tool.exe"; fi
if [ ! -f "$EXE" ]; then
    echo "llm-tool binary not found in $SCRIPT_DIR/bin" >&2
    exit 1
fi
if [ ! -x "$EXE" ]; then chmod +x "$EXE" 2>/dev/null || true; fi

set -- verify "$@"
exec "$EXE" "$@"
