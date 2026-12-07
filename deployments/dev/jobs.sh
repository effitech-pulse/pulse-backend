#!/usr/bin/env bash
set -euo pipefail
umask 077
HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
if [[ -z ${GO_BIN:-} ]]; then
  if command -v go >/dev/null 2>&1; then
    GO_BIN=$(command -v go)
  elif [[ -x "$HOME/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.25.12.darwin-arm64/bin/go" ]]; then
    GO_BIN="$HOME/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.25.12.darwin-arm64/bin/go"
  fi
  export GO_BIN
fi
exec "${PYTHON_BIN:-python3}" "$HERE/jobs_manifest.py" "$@"
