#!/usr/bin/env bash
# Filters a Go coverage profile to exclude auto-generated files and test/fake helpers,
# writing business-code-only coverage to the output file.
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "Usage: $0 <input.out> <output.out>" >&2
  exit 1
fi

INPUT="$1"
OUTPUT="$2"

if [ ! -f "$INPUT" ]; then
  echo "Input coverage file not found: $INPUT" >&2
  exit 1
fi

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BACKEND_DIR="$REPO_ROOT/backend"
MODULE="github.com/repoorbit/repoorbit/backend"

python3 - "$INPUT" "$OUTPUT" "$BACKEND_DIR" "$MODULE" <<'PY'
import os
import re
import sys

input_path, output_path, backend_dir, module = sys.argv[1:5]

generated_re = re.compile(r"^// Code generated .* DO NOT EDIT\.")
excluded_files = set()

for root, _, files in os.walk(backend_dir):
    for name in files:
        if not name.endswith(".go"):
            continue
        full = os.path.join(root, name)
        try:
            with open(full, "r", encoding="utf-8", errors="ignore") as f:
                for _ in range(5):
                    line = f.readline()
                    if not line:
                        break
                    if generated_re.search(line):
                        rel = os.path.relpath(full, backend_dir).replace(os.sep, "/")
                        excluded_files.add(f"{module}/{rel}")
                        break
        except OSError:
            continue

excluded_prefixes = (
    f"{module}/internal/testutil/",
    f"{module}/cmd/fakegithub/",
    f"{module}/cmd/internal/processtest/",
    f"{module}/internal/githubapp/fake/",
)

with open(input_path, "r", encoding="utf-8") as src, open(output_path, "w", encoding="utf-8") as dst:
    for idx, line in enumerate(src):
        if idx == 0 and line.startswith("mode:"):
            dst.write(line)
            continue
        file_part = line.split(":", 1)[0]
        if file_part in excluded_files or file_part.startswith(excluded_prefixes):
            continue
        dst.write(line)
PY
