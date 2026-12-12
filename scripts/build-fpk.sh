#!/bin/bash
set -euo pipefail
python=python3
if [[ ${OSTYPE:-} == msys* ]]; then python=python; fi
exec "$python" "$(dirname "$0")/build_fpk.py" "$@"
