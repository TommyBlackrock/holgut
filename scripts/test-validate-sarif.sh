#!/usr/bin/env bash
set -euo pipefail

binary=${1:?usage: bash scripts/test-validate-sarif.sh /absolute/path/to/holgut}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
mkdir migrations
printf '%s\n' '-- +holgut Up' 'SELECT 1;' '-- +holgut Down' 'SELECT 2;' > migrations/20270102000001_probe.sql
unset HOLGUT_CONFIG OTEL_EXPORTER_OTLP_TRACES_ENDPOINT

"$binary" validate --dir ./migrations --strict --format sarif > clean.sarif
jq -e '.version == "2.1.0" and .runs[0].results == []' clean.sarif > /dev/null

printf '%s\n' '-- +holgut Up' 'DROP TABLE example;' '-- +holgut Down' 'SELECT 2;' > migrations/20270102000001_probe.sql
status=0
"$binary" validate --dir ./migrations --strict --format sarif > warning.sarif || status=$?
if [[ $status != 1 ]]; then
  printf 'Expected strict validation to return 1, got %s\n' "$status" >&2
  exit 1
fi
jq -e '.version == "2.1.0" and any(.runs[0].results[];
  .ruleId == "HG001_DROP_TABLE" and .level == "warning" and
  .locations[0].physicalLocation.artifactLocation.uri == "migrations/20270102000001_probe.sql"
)' warning.sarif > /dev/null

status=0
"$binary" validate --config missing.yaml --dir ./migrations --strict --format sarif > usage.sarif 2> usage.err || status=$?
if [[ $status != 2 || -s usage.sarif || ! -s usage.err ]]; then
  printf 'Expected a usage error on stderr and no SARIF report, got exit %s\n' "$status" >&2
  exit 1
fi
printf 'SARIF smoke test passed (clean, strict rejection, usage error)\n'
