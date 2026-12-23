#!/bin/sh
# @author yinlb, kimi-flash, deepseek-flash
# Thin wrapper around the Go selfcheck engine in llm-tool.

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

BASE_URL="http://127.0.0.1:8080"
MODEL_PATH=""
CONTEXT=""
RESULT_FILE=""

while [ "$#" -gt 0 ]; do
    case "$1" in
        --base-url|--model-path|--context|--result-file)
            if [ "$#" -lt 2 ]; then echo "missing value for $1" >&2; exit 1; fi
            case "$1" in
                --base-url) BASE_URL="$2" ;;
                --model-path) MODEL_PATH="$2" ;;
                --context) CONTEXT="$2" ;;
                --result-file) RESULT_FILE="$2" ;;
            esac
            shift 2
            ;;
        -h|--help)
            exec "$EXE" selfcheck --help
            ;;
        *)
            echo "unknown argument: $1" >&2
            exit 1
            ;;
    esac
done

set -- selfcheck --base-url "$BASE_URL"
if [ -n "$MODEL_PATH" ]; then set -- "$@" --model-path "$MODEL_PATH"; fi
if [ -n "$CONTEXT" ]; then set -- "$@" --context "$CONTEXT"; fi
if [ -n "$RESULT_FILE" ]; then set -- "$@" --result-file "$RESULT_FILE"; fi
exec "$EXE" "$@"
