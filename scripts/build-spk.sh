#!/bin/bash
set -euo pipefail
python="$(command -v python3 || command -v python)"
exec "$python" "$(dirname "$0")/build_spk.py" "$@"
